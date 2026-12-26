package ingest

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
)

const (
	// KeyPurpose ties the server's sealed key to its use.
	KeyPurpose = "server key for collectors"

	joinTimeout  = 5 * time.Second
	maxLookups   = 4 // At the same time, for keys that may be of strangers. More wait.
	maxAsking    = 1 // The same for requests, which wait for each other anyway.
	joinRate     = 5 // Each second, from one network. Many collectors may share an address.
	joinBurst    = 100
	identifyWait = 5 * time.Second
	identifyEach = 10 * time.Second // An administrator may have made a new one.
)

// ServerIdentity returns the key that all servers of this installation prove
// themselves with to collectors. The first one to ask makes it.
func ServerIdentity(ctx context.Context, meta *metastore.Store, box *alert.Box) (*pki.Identity, error) {
	j, err := meta.Joining(ctx)
	if err != nil {
		return nil, err
	}
	if j.Key == nil {
		id, err := pki.NewIdentity()
		if err != nil {
			return nil, err
		}
		sealed, err := box.SealText(KeyPurpose, string(id.PEM()))
		if err != nil {
			return nil, err
		}
		if j, err = meta.ServerKey(ctx, sealed, id.Fingerprint); err != nil {
			return nil, err
		}
	}
	text, err := box.OpenText(KeyPurpose, j.Key)
	if err != nil {
		return nil, err
	}
	return pki.ParseIdentity([]byte(text))
}

// NewServerIdentity replaces that key, because somebody else may know it or
// because it cannot be read any more. Collectors that joined have to be told the
// new fingerprint, but keep their own keys.
func NewServerIdentity(ctx context.Context, meta *metastore.Store, box *alert.Box) (string, error) {
	id, err := pki.NewIdentity()
	if err != nil {
		return "", err
	}
	sealed, err := box.SealText(KeyPurpose, string(id.PEM()))
	if err != nil {
		return "", err
	}
	return id.Fingerprint, meta.ReplaceServerKey(ctx, sealed, id.Fingerprint)
}

// Identify gets the server's key, however long the database takes. Until then,
// and without a secret key, only collectors with certificates can connect.
func (s *Server) Identify(ctx context.Context) {
	for {
		wait := identifyWait
		id, err := ServerIdentity(ctx, s.meta, s.box)
		switch {
		case err == nil:
			wait = identifyEach
			s.learnKeys(ctx)
			if old := s.identity.Swap(id); old == nil || old.Fingerprint != id.Fingerprint {
				s.log.Info("collectors can join", "server_key", id.Fingerprint)
			}
		case errors.Is(err, alert.ErrNoKey):
			s.log.Info("collectors cannot join with a key of their own, because BGPX_SECRET_KEY is not set")
			<-ctx.Done()
			return
		case ctx.Err() != nil:
			return
		default:
			s.log.Error("could not get the server's key for collectors", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Credentials takes collectors with keys, and those with certificates if there
// is an authority.
func (s *Server) Credentials(authority *tls.Config) credentials.TransportCredentials {
	return &door{TransportCredentials: credentials.NewTLS(pki.Server(s.identity.Load, authority)), s: s}
}

// door lets nobody past the handshake who was not accepted. A collector that
// asks to join gets its answer here, and never reaches gRPC.
type door struct {
	credentials.TransportCredentials
	s *Server
}

// keyInfo tells who is on a connection that was let in by its key.
type keyInfo struct {
	credentials.TLSInfo
	collector, fingerprint string
}

func (d *door) Clone() credentials.TransportCredentials {
	return &door{TransportCredentials: d.TransportCredentials.Clone(), s: d.s}
}

func (d *door) ServerHandshake(raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := d.TransportCredentials.ServerHandshake(raw)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // gRPC knows these
	}
	ti, ok := info.(credentials.TLSInfo)
	if ok && len(ti.State.VerifiedChains) > 0 {
		return conn, info, nil
	}
	if !ok || len(ti.State.PeerCertificates) == 0 {
		_ = conn.Close()
		return nil, nil, errors.New("the collector showed no key")
	}
	fp, remote := pki.Fingerprint(ti.State.PeerCertificates[0]), raw.RemoteAddr().String()
	ctx, cancel := context.WithTimeout(context.Background(), joinTimeout)
	defer cancel()
	if ti.State.NegotiatedProtocol == pki.ProtoJoin {
		_ = conn.SetDeadline(time.Now().Add(joinTimeout))
		d.s.answer(ctx, conn, fp, remote)
		_ = conn.Close()
		return nil, nil, credentials.ErrConnDispatched
	}
	if !d.s.allowed(fp, remote) {
		_ = conn.Close()
		return nil, nil, errors.New("too many connections")
	}
	id, err := d.s.collectorOf(ctx, fp)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, keyInfo{TLSInfo: ti, collector: id, fingerprint: fp}, nil
}

// allowed limits how often somebody can cause work. Strangers count by where they
// come from. Collectors that were accepted count by their key, so that a stranger
// behind the same address cannot use up what they need to come back.
func (s *Server) allowed(fp, remote string) bool {
	if keys := s.accepted.Load(); keys != nil && (*keys)[fp] {
		return s.asking.Allow(fp)
	}
	return s.asking.Allow(near(remote))
}

func (s *Server) learnKeys(ctx context.Context) {
	fps, err := s.meta.AcceptedKeys(ctx)
	if err != nil {
		return // What it knows is good enough until the next time.
	}
	keys := make(map[string]bool, len(fps))
	for _, fp := range fps {
		keys[fp] = true
	}
	s.accepted.Store(&keys)
}

// near is what limits count by. Whoever has one IPv6 address has all of the /64.
func near(remote string) string {
	a, err := netip.ParseAddrPort(remote)
	if err != nil || a.Addr().Unmap().Is4() {
		host, _, _ := net.SplitHostPort(remote)
		return host
	}
	return netip.PrefixFrom(a.Addr().WithZone(""), 64).Masked().String()
}

func (s *Server) answer(ctx context.Context, conn net.Conn, fp, remote string) {
	busy := &join.Answer{State: join.Busy, Message: "The server is busy."}
	if !s.allowed(fp, remote) {
		_ = join.Write(conn, busy)
		return
	}
	// Whoever connects and says nothing uses up nothing that others need.
	r, err := join.Read(conn)
	if err != nil {
		return
	}
	_ = join.Write(conn, s.consider(ctx, r, fp, remote))
}

// collectorOf looks for the owner of a key. Strangers can cause this, so only a
// few run at once, and the database stays free for the rest of the server.
func (s *Server) collectorOf(ctx context.Context, fp string) (string, error) {
	if !enter(ctx, s.lookups) {
		return "", metastore.ErrUnavailable
	}
	defer func() { <-s.lookups }()
	return s.meta.CollectorOf(ctx, fp)
}

func (s *Server) askToJoin(ctx context.Context, k *metastore.CollectorKey, proven bool) (refused bool, err error) {
	if !enter(ctx, s.requests) {
		return false, metastore.ErrUnavailable
	}
	defer func() { <-s.requests }()
	if proven {
		return false, s.meta.AdmitCollector(ctx, k)
	}
	return s.meta.AskToJoin(ctx, k)
}

// proven tells whether a collector has the pass for its name.
func (s *Server) proven(r *join.Request, fp string) bool {
	id := s.identity.Load()
	return r.Proof != "" && r.Name != "" && id != nil && join.Proven(r.Proof, s.box.CollectorPass(r.Name), r.Name, fp, id.Fingerprint)
}

// enter waits for a free place.
func enter(ctx context.Context, places chan struct{}) bool {
	select {
	case places <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// consider decides about a collector that asks to join, and proves to one with a
// pass that this is the server which the pass is from.
func (s *Server) consider(ctx context.Context, r *join.Request, fp, remote string) *join.Answer {
	proven := s.proven(r, fp)
	a := s.decide(ctx, r, fp, remote, proven)
	if id := s.identity.Load(); proven && id != nil {
		a.Proof = join.Welcome(s.box.CollectorPass(r.Name), r.Name, fp, id.Fingerprint)
	}
	return a
}

func (s *Server) decide(ctx context.Context, r *join.Request, fp, remote string, proven bool) *join.Answer {
	log := s.log.With("key", fp, "name", r.Name, "remote", remote)
	failed := func(err error) *join.Answer {
		log.Error("could not answer a collector", "error", err)
		return &join.Answer{State: join.Busy, Message: "The server cannot answer right now."}
	}
	id, err := s.collectorOf(ctx, fp)
	switch {
	case err == nil:
		return &join.Answer{State: join.Accepted, ID: id}
	case errors.Is(err, metastore.ErrRevoked):
		return &join.Answer{State: join.Revoked, Message: "An administrator withdrew its access."}
	case !errors.Is(err, metastore.ErrNotFound):
		return failed(err)
	}
	k := &metastore.CollectorKey{Fingerprint: fp, Name: r.Name, Location: r.Location, Version: r.Version, RemoteAddr: remote}
	refused, err := s.askToJoin(ctx, k, proven)
	over := errors.Is(err, metastore.ErrPassRevoked)
	if over { // It is like any other then.
		proven = false
		refused, err = s.askToJoin(ctx, k, false)
	}
	switch {
	case errors.Is(err, metastore.ErrRevoked):
		return &join.Answer{State: join.Revoked, Message: "An administrator withdrew the access of this name."}
	case errors.Is(err, metastore.ErrClosed):
		return &join.Answer{State: join.Closed, Message: "The server takes no requests from this address."}
	case errors.Is(err, metastore.ErrTooMany):
		log.Warn("refused a request to join, because too many wait already")
		return &join.Answer{State: join.Busy, Message: "Too many collectors wait for approval."}
	case err != nil:
		return failed(err)
	case proven:
		log.Info("approved a collector by its pass", "collector", r.Name)
		if err := s.meta.Audit(ctx, "pass of the installation", "collector.accept", r.Name, host(remote), map[string]any{"key": fp}); err != nil {
			log.Error("could not write the audit log", "error", err)
		}
		return &join.Answer{State: join.Accepted, ID: r.Name}
	case refused:
		return &join.Answer{State: join.Refused, Message: "An administrator denied it."}
	case over:
		return &join.Answer{State: join.Waiting, Message: "A collector with this name was cut off or removed before, so its pass does not count any more. An administrator has to approve it."}
	case r.Proof != "":
		return &join.Answer{State: join.Waiting, Message: "Its pass is wrong, so an administrator has to approve it."}
	}
	return &join.Answer{State: join.Waiting, Message: "An administrator has to approve it, under Collectors in the web interface."}
}

func host(remote string) string {
	h, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return h
}
