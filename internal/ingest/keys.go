package ingest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"strings"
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
	if !d.s.asking.Allow(near(remote)) {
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
	if !s.asking.Allow(near(remote)) {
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

func (s *Server) askToJoin(ctx context.Context, k *metastore.CollectorKey, hash []byte) (string, bool, error) {
	if !enter(ctx, s.requests) {
		return "", false, metastore.ErrUnavailable
	}
	defer func() { <-s.requests }()
	return s.meta.AskToJoin(ctx, k, hash)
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

// consider decides about a collector that asks to join.
func (s *Server) consider(ctx context.Context, r *join.Request, fp, remote string) *join.Answer {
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
	var hash []byte
	note := ""
	if r.Code != "" {
		hash = HashCode(r.Code)
		note = " The code was not accepted: it is wrong, was used, or is too old."
	}
	id, refused, err := s.askToJoin(ctx, k, hash)
	if errors.Is(err, metastore.ErrConflict) {
		note = " The code was not accepted: another collector has that name."
		id, refused, err = s.askToJoin(ctx, k, nil)
	}
	switch {
	case errors.Is(err, metastore.ErrClosed):
		return &join.Answer{State: join.Closed, Message: "The server takes no requests from this address." + note}
	case errors.Is(err, metastore.ErrTooMany):
		log.Warn("refused a request to join, because too many wait already")
		return &join.Answer{State: join.Busy, Message: "Too many collectors wait for approval."}
	case err != nil:
		return failed(err)
	case id != "":
		log.Info("accepted a collector by its code", "collector", id)
		if err := s.meta.Audit(ctx, "one-time code", "collector.accept", id, host(remote), map[string]any{"key": fp}); err != nil {
			log.Error("could not write the audit log", "error", err)
		}
		return &join.Answer{State: join.Accepted, ID: id}
	case refused:
		return &join.Answer{State: join.Refused, Message: "An administrator refused it." + note}
	}
	return &join.Answer{State: join.Waiting, Message: "An administrator has to accept it." + note}
}

func host(remote string) string {
	h, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return h
}

// HashCode is how codes are stored. They are long and random, so that a plain
// hash is enough.
func HashCode(code string) []byte {
	h := sha256.Sum256([]byte("collector code\x00" + strings.TrimSpace(code)))
	return h[:]
}
