package collector

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	return BMPRouter{Name: n.GetName(), Address: n.GetAddress(), Location: n.GetLocation(), Addresses: n.GetAddresses(), password: n.GetPassword()}
}

// merge adds the server's part to a file. skipped names what the file already has.
func merge(file *Config, managed *pb.Config) (merged *Config, skipped []string) {
	c := *file
	if x := managed.GetSettings(); x != nil {
		c.ID = x.GetCollectorId()
		if !file.alone() { // Otherwise the file says the rest, and the server knows that it does.
			c.Location = x.GetLocation()
			c.configure(x)
		}
	}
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

// configure takes over what the server says the collector should do.
func (c *Config) configure(x *pb.Settings) {
	if x.GetMaxPrefixes() > 0 {
		c.BGP.MaxPrefixes = int(x.GetMaxPrefixes())
	}
	listen := x.GetListen()
	if len(listen) == 0 {
		listen = []string{"0.0.0.0", "::"}
	}
	if x.GetAsn() != 0 {
		c.BGP.ASN, c.BGP.RouterID, c.BGP.Listen = x.GetAsn(), x.GetRouterId(), nil
		for _, l := range listen {
			c.BGP.Listen = append(c.BGP.Listen, net.JoinHostPort(l, strconv.FormatUint(uint64(x.GetBgpPort()), 10)))
		}
	}
	if x.GetBmpPort() != 0 {
		port := strconv.FormatUint(uint64(x.GetBmpPort()), 10)
		c.BMP.Listen, c.BMP.also = net.JoinHostPort("", port), nil
		for i, l := range x.GetListen() {
			if a := net.JoinHostPort(l, port); i == 0 {
				c.BMP.Listen = a
			} else {
				c.BMP.also = append(c.BMP.also, a)
			}
		}
	}
}

// CheckSettings reports what is wrong with a collector's settings.
func CheckSettings(x *pb.Settings) error {
	for _, l := range x.GetListen() {
		if _, err := netip.ParseAddr(l); err != nil {
			return fmt.Errorf("%q is not an address of a machine", l)
		}
	}
	if x.GetAsn() == 0 {
		return nil
	}
	if a, err := netip.ParseAddr(x.GetRouterId()); err != nil || !a.Is4() || a.IsUnspecified() {
		return errors.New("the router ID must look like an IPv4 address")
	}
	c := &Config{}
	c.configure(x)
	sc, err := c.Speaker()
	if err != nil {
		return err
	}
	return sc.Validate()
}

// anew tells whether settings differ in a way that needs a fresh start.
func anew(a, b *pb.Settings) bool {
	plain := func(x *pb.Settings) *pb.Settings {
		c, _ := proto.Clone(x).(*pb.Settings)
		if c == nil {
			c = &pb.Settings{}
		}
		c.CollectorId, c.Location = "", ""
		return c
	}
	return !proto.Equal(plain(a), plain(b))
}

// Reload applies neighbor, BMP router and location changes from the file.
// Other settings need a restart.
func (c *Collector) Reload(file *Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next, _ := merge(file, c.managed)
	if err := c.apply(next); err != nil {
		return err
	}
	c.file = file
	return nil
}

// Manage applies what the server sent and tells how that went. A configuration
// that cannot be used leaves the running one in place.
func (c *Collector) Manage(managed *pb.Config) *pb.ConfigStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold(managed)
	if !c.file.alone() && anew(c.managed.GetSettings(), managed.GetSettings()) {
		next, _ := merge(c.file, managed)
		if err := next.validate(); err != nil {
			c.log.Error("cannot use the settings from the server, keeping the running ones", "error", err)
			return &pb.ConfigStatus{Revision: c.managed.GetRevision(), Problem: err.Error()}
		}
		if err := c.remember(managed); err != nil {
			c.log.Error("could not store the settings from the server", "error", err)
			return &pb.ConfigStatus{Revision: c.managed.GetRevision(), Problem: "the settings could not be stored on disk: " + err.Error()}
		}
		c.log.Info("starting again with new settings from the server")
		c.again()
		return nil
	}
	next, skipped := merge(c.file, managed)
	if err := c.apply(next); err != nil {
		c.log.Error("cannot use the configuration from the server, keeping the running one", "error", err)
		return &pb.ConfigStatus{Revision: c.managed.GetRevision(), Problem: err.Error()}
	}
	c.managed = managed
	c.skipped, c.unsaved = skipped, c.remember(managed)
	if c.unsaved != nil {
		c.log.Error("could not store the configuration from the server", "error", c.unsaved)
	}
	c.log.Info("configuration from the server applied", "revision", managed.GetRevision(), "neighbors", len(managed.GetNeighbors()))
	return c.status()
}

// hold takes over for how long to keep the tables of sessions that ended.
func (c *Collector) hold(managed *pb.Config) {
	wait := time.Duration(managed.GetHoldRoutes()) * time.Second
	c.pipeline.Hold(wait)
	c.pipeline.Renew(managed.GetRenew())
	if managed.HoldRoutes == nil && c.keeps {
		// This is an older server. It withdraws every table whose session ends,
		// and would never get back what was not sent again.
		c.log.Warn("the server cannot take over kept routes, starting again to send all of them")
		c.pipeline.GiveUp(c.again)
	}
	if managed.HoldRoutes != nil {
		c.pipeline.Understood()
	}
	c.keeps = c.keeps || wait > 0
}

// status says which configuration is in use and what is wrong with it. The
// caller holds the lock.
func (c *Collector) status() *pb.ConfigStatus {
	var problems []string
	if c.unsaved != nil {
		problems = append(problems, "the configuration is in use but could not be stored on disk")
	}
	if len(c.skipped) > 0 {
		problems = append(problems, "the collector's own file already has "+strings.Join(c.skipped, ", ")+", and it wins")
	}
	where := "the collector's file has"
	if !c.file.alone() {
		where = "its settings have"
	}
	wants := func(bmp bool) bool {
		return slices.ContainsFunc(c.managed.GetNeighbors(), func(n *pb.Neighbor) bool { return (n.GetProtocol() == "bmp") == bmp })
	}
	if c.speaker == nil && wants(false) {
		problems = append(problems, where+" no AS number and router ID, so it cannot speak BGP")
	}
	if c.station == nil && wants(true) {
		problems = append(problems, where+" no BMP port, so it cannot receive BMP")
	}
	for _, name := range slices.Sorted(maps.Keys(c.unbound)) {
		problems = append(problems, c.unbound[name])
	}
	return &pb.ConfigStatus{Revision: c.managed.GetRevision(), Problem: strings.Join(problems, "; ")}
}

// apply puts a configuration to use, all of it or nothing.
func (c *Collector) apply(cfg *Config) error {
	routers, err := cfg.BMPRouters()
	if err != nil {
		return err
	}
	if c.speaker != nil {
		sc, err := cfg.Speaker()
		if err != nil {
			return err
		}
		if err := c.speaker.Reload(sc.Neighbors); err != nil {
			return fmt.Errorf("reload BGP: %w", err)
		}
	}
	if c.station != nil {
		if err := c.station.SetRouters(routers); err != nil {
			err = fmt.Errorf("reload BMP: %w", err)
			if c.speaker == nil {
				return err
			}
			before, _ := merge(c.file, c.managed)
			sc, undo := before.Speaker()
			if undo == nil {
				undo = c.speaker.Reload(sc.Neighbors)
			}
			return errors.Join(err, undo)
		}
	}
	return nil
}

// remember keeps the server's part for the next start. It holds passwords.
func (c *Collector) remember(managed *pb.Config) error {
	plain, _ := proto.Clone(managed).(*pb.Config)
	plain.HoldRoutes, plain.Renew = nil, nil // The next server may not know of them.
	b, err := proto.Marshal(plain)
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

func stored(dir string) (*pb.Config, error) {
	b, err := os.ReadFile(filepath.Join(dir, managedFile)) //nolint:gosec // inside the data directory
	if err != nil {
		return nil, fmt.Errorf("read stored configuration: %w", err)
	}
	m := &pb.Config{}
	if err := proto.Unmarshal(b, m); err != nil {
		return nil, fmt.Errorf("read stored configuration: %w", err)
	}
	return m, nil
}

func (c *Collector) remembered() *pb.Config {
	m, err := stored(c.cfg.Spool.Dir)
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
