package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jvoss/bgpexplorer/internal/alert"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// PasswordPurpose ties sealed session passwords to their use.
const PasswordPurpose = "neighbor password"

const (
	recheckConfig = time.Minute // In case a notification got lost.
	retryConfig   = 5 * time.Second
)

// Manage makes the server tell collectors which routers to accept. hub says
// when that changed, box holds the passwords.
func (s *Server) Manage(hub *live.Hub, box *alert.Box) { s.hub, s.box = hub, box }

// HoldRoutes sets for how long collectors keep the routes of a session that
// ended. Zero withdraws them at once.
func (s *Server) HoldRoutes(d time.Duration) {
	n := uint32(d / time.Second) //nolint:gosec // an hour at most
	s.hold = &n
}

// configure keeps one collector's configuration up to date while it is
// connected, and says so to denied when the collector may no longer be.
func (s *Server) configure(ctx context.Context, id, key string, log *slog.Logger, send func(*pb.StreamResponse) error, denied chan<- struct{}) {
	sub, leave := s.hub.Subscribe("")
	defer leave()
	last := ""
	for {
		wait := recheckConfig
		// If the database cannot say, the collector stays: it cannot store
		// anything meanwhile either.
		if ok, err := s.meta.Admitted(ctx, id, key); err == nil && !ok {
			select {
			case denied <- struct{}{}:
			default:
			}
			return
		}
		cfg, err := s.config(ctx, id)
		if err == nil && cfg.GetRevision() != last {
			if err = s.meta.ConfigSent(ctx, id, cfg.GetRevision()); err == nil {
				if send(&pb.StreamResponse{Config: cfg}) != nil {
					return // The stream is over.
				}
				last = cfg.GetRevision()
			}
		}
		if err != nil && ctx.Err() == nil {
			log.Error("could not configure collector", "error", err)
			wait = retryConfig
		}
		if !changed(ctx, sub, wait) {
			return
		}
	}
}

// changed waits for news about the configuration. It returns false when the
// context ends.
func changed(ctx context.Context, sub *live.Subscriber, limit time.Duration) bool {
	t := time.NewTimer(limit)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		case <-sub.Ready():
			if topics := sub.Take().Topics; slices.Contains(topics, live.Collectors) || slices.Contains(topics, live.Resync) {
				return true
			}
		}
	}
}

func (s *Server) config(ctx context.Context, id string) (*pb.Config, error) {
	ns, err := s.meta.NeighborsFor(ctx, id)
	if err != nil {
		return nil, err
	}
	ls, err := s.meta.Locations(ctx)
	if err != nil {
		return nil, err
	}
	// The revision comes from when entries changed, not from what they say, so
	// that it reveals nothing about passwords.
	h := sha256.New()
	c := &pb.Config{HoldRoutes: s.hold}
	if s.hold != nil {
		_, _ = fmt.Fprintln(h, "hold", *s.hold)
	}
	renew, err := s.meta.Renewals(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, r := range renew {
		_, _ = fmt.Fprintln(h, "renew", r.PeerID, r.TableID)
		c.Renew = append(c.Renew, r.PeerID)
	}
	for i := range ns {
		n := &ns[i]
		_, _ = fmt.Fprintln(h, "neighbor", n.ID, n.UpdatedAt.UnixMicro())
		x := Message(n)
		if n.Password != nil {
			if x.Password, err = s.box.OpenText(PasswordPurpose, n.Password); err != nil {
				return nil, fmt.Errorf("password of %s: %w", n.Address, err)
			}
		}
		c.Neighbors = append(c.Neighbors, x)
	}
	for _, l := range ls {
		_, _ = fmt.Fprintln(h, "location", l.ID, l.UpdatedAt.UnixMicro())
		c.Places = append(c.Places, &pb.Place{Name: l.Name, Ranges: l.Ranges})
	}
	x, at, err := s.meta.SettingsOf(ctx, id)
	if err == nil {
		_, _ = fmt.Fprintln(h, "settings", at.UnixMicro())
		c.Settings = SettingsMessage(&x)
	} else if !errors.Is(err, metastore.ErrNotFound) {
		return nil, err
	}
	c.Revision = hex.EncodeToString(h.Sum(nil))[:12]
	return c, nil
}

// Message is a neighbor as collectors get it, without its password.
func Message(n *metastore.Neighbor) *pb.Neighbor {
	//nolint:gosec // the API checks the ranges
	return &pb.Neighbor{Protocol: n.Protocol, Name: n.Name, Address: n.Address, Asn: uint32(n.ASN), LocalAsn: uint32(n.LocalASN), Families: n.Families,
		Location: n.Location, Addresses: n.Addresses, AddPath: n.AddPath, HoldTime: uint32(n.HoldTime), Connect: n.Connect, Port: uint32(n.Port),
		TtlSecurity: uint32(n.TTLSecurity)}
}

// SettingsMessage is what a collector is told to do.
func SettingsMessage(c *metastore.CollectorSettings) *pb.Settings {
	//nolint:gosec // the API checks the ranges
	return &pb.Settings{CollectorId: c.ID, Location: c.Location, Asn: uint32(c.ASN), RouterId: c.RouterID, Listen: c.Listen,
		BgpPort: uint32(c.BGPPort), BmpPort: uint32(c.BMPPort), MaxPrefixes: uint32(c.MaxPrefixes)}
}
