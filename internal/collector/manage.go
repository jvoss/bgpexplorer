package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

// The routers a collector accepts come from its own file and from the server.
// The server's part is kept on disk, so that a collector that restarts while
// the server is away still knows its routers. Where both name an address, the
// file wins: it is what somebody on the machine can rely on.

const managedFile = "managed.pb"

// CheckNeighbor reports what is wrong with a neighbor, in words for the person
// who entered it.
func CheckNeighbor(n *pb.Neighbor) error {
	if n.GetProtocol() == "bmp" {
		c := &Config{}
		c.BMP.Routers = []BMPRouter{bmpRouter(n)}
		_, err := c.BMPRouters()
		return err
	}
	x := bgpNeighbor(n)
	sn, err := x.convert()
	if err != nil {
		return err
	}
	return sn.Validate()
}

// CheckPlaces reports what is wrong with a list of locations.
func CheckPlaces(places []*pb.Place) error {
	c := &Config{Locations: map[string][]string{}}
	for _, p := range places {
		c.Locations[p.GetName()] = append(c.Locations[p.GetName()], p.GetRanges()...)
	}
	_, err := c.places()
	return err
}

// Range reads an address or a range in its usual form.
func Range(s string) (string, error) {
	p, err := parsePrefix(strings.TrimSpace(s))
	if err != nil {
		return "", err
	}
	if p.IsSingleIP() {
		return p.Addr().String(), nil
	}
	return p.String(), nil
}

func bgpNeighbor(n *pb.Neighbor) Neighbor {
	return Neighbor{Name: n.GetName(), Address: n.GetAddress(), ASN: n.GetAsn(), LocalASN: n.GetLocalAsn(), password: n.GetPassword(),
		Families: n.GetFamilies(), Location: n.GetLocation(), Addresses: n.GetAddresses(), AddPath: n.GetAddPath(),
		HoldTime: time.Duration(n.GetHoldTime()) * time.Second, Connect: n.GetConnect(),
		Port: uint16(n.GetPort()), TTLSecurity: uint8(n.GetTtlSecurity())} //nolint:gosec // the server checks both
}

func bmpRouter(n *pb.Neighbor) BMPRouter {
	return BMPRouter{Name: n.GetName(), Address: n.GetAddress(), Location: n.GetLocation(), Addresses: n.GetAddresses()}
}

// merge adds the server's part to a file. skipped names what the file already has.
func merge(file *Config, managed *pb.Config) (merged *Config, skipped []string) {
	c := *file
	c.BGP.Neighbors, c.BMP.Routers = slices.Clone(file.BGP.Neighbors), slices.Clone(file.BMP.Routers)
	taken := map[string]bool{}
	key := func(protocol, address string) string {
		if r, err := Range(address); err == nil {
			address = r
		}
		return protocol + " " + address
	}
	for i := range file.BGP.Neighbors {
		taken[key("bgp", file.BGP.Neighbors[i].Address)] = true
	}
	for i := range file.BMP.Routers {
		taken[key("bmp", file.BMP.Routers[i].Address)] = true
	}
	for _, n := range managed.GetNeighbors() {
		k := key(n.GetProtocol(), n.GetAddress())
		switch {
		case taken[k]:
			skipped = append(skipped, n.GetAddress())
		case n.GetProtocol() == "bmp":
			c.BMP.Routers = append(c.BMP.Routers, bmpRouter(n))
		default:
			c.BGP.Neighbors = append(c.BGP.Neighbors, bgpNeighbor(n))
		}
	}
	c.Locations = map[string][]string{}
	for name, ranges := range file.Locations {
		c.Locations[name] = slices.Clone(ranges)
		for _, r := range ranges {
			taken[key("at", r)] = true
		}
	}
	for _, p := range managed.GetPlaces() {
		for _, r := range p.GetRanges() {
			if !taken[key("at", r)] {
				c.Locations[p.GetName()] = append(c.Locations[p.GetName()], r)
			}
		}
	}
	return &c, skipped
}

// Reload applies neighbor, BMP router and location changes from the file.
// Other settings need a restart.
func (c *Collector) Reload(ctx context.Context, file *Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next, _ := merge(file, c.managed)
	if err := c.apply(ctx, next); err != nil {
		return err
	}
	c.file = file
	return nil
}

// Manage applies what the server sent and tells how that went. A configuration
// that cannot be used leaves the running one in place.
func (c *Collector) Manage(ctx context.Context, managed *pb.Config) *pb.ConfigStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	next, skipped := merge(c.file, managed)
	if err := c.apply(ctx, next); err != nil {
		c.log.Error("cannot use the configuration from the server, keeping the running one", "error", err)
		return &pb.ConfigStatus{Revision: c.managed.GetRevision(), Problem: err.Error()}
	}
	c.managed = managed
	var problems []string
	if err := c.remember(managed); err != nil {
		c.log.Error("could not store the configuration from the server", "error", err)
		problems = append(problems, "the configuration is in use but could not be stored on disk")
	}
	if len(skipped) > 0 {
		problems = append(problems, "the collector's own file already has "+strings.Join(skipped, ", ")+", and it wins")
	}
	if c.speaker == nil && slices.ContainsFunc(managed.GetNeighbors(), func(n *pb.Neighbor) bool { return n.GetProtocol() != "bmp" }) {
		problems = append(problems, "the collector's file has no bgp.asn and bgp.router_id, so it cannot speak BGP")
	}
	if c.station == nil && slices.ContainsFunc(managed.GetNeighbors(), func(n *pb.Neighbor) bool { return n.GetProtocol() == "bmp" }) {
		problems = append(problems, "the collector's file has no bmp.listen, so it cannot receive BMP")
	}
	c.log.Info("configuration from the server applied", "revision", managed.GetRevision(), "neighbors", len(managed.GetNeighbors()))
	return &pb.ConfigStatus{Revision: managed.GetRevision(), Problem: strings.Join(problems, "; ")}
}

func (c *Collector) apply(ctx context.Context, cfg *Config) error {
	routers, err := cfg.BMPRouters()
	if err != nil {
		return err
	}
	if c.speaker != nil {
		sc, err := cfg.Speaker()
		if err != nil {
			return err
		}
		if err := c.speaker.Reload(ctx, sc.Neighbors); err != nil {
			return fmt.Errorf("reload BGP: %w", err)
		}
	}
	if c.station != nil {
		c.station.SetRouters(routers)
	}
	return nil
}

// remember keeps the server's part for the next start. It holds passwords.
func (c *Collector) remember(managed *pb.Config) error {
	b, err := proto.Marshal(managed)
	if err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	f, err := os.CreateTemp(c.cfg.Spool.Dir, ".managed")
	if err != nil {
		return fmt.Errorf("store configuration: %w", err)
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(c.cfg.Spool.Dir, managedFile))
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("store configuration: %w", err)
	}
	return nil
}

func (c *Collector) remembered() *pb.Config {
	b, err := os.ReadFile(filepath.Join(c.cfg.Spool.Dir, managedFile))
	m := &pb.Config{}
	if err == nil {
		err = proto.Unmarshal(b, m)
	}
	if err == nil {
		merged, _ := merge(c.file, m)
		err = merged.validate()
	}
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.log.Error("cannot use the stored configuration, waiting for the server", "error", err)
		}
		return nil
	}
	return m
}

var _ speaker.Describer = (*Pipeline)(nil)
