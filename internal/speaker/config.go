// Package speaker is a receive-only BGP speaker.
//
// It negotiates sessions and reads UPDATE messages. It deliberately has no
// function that sends an UPDATE, so a collector cannot inject or leak routes
// into the network it observes, whatever its configuration says.
package speaker

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

const (
	defaultHoldTime = 180 * time.Second
	minHoldTime     = 3 * time.Second
	// MaxPassword is how long a password can be, in bytes: TCP_MD5SIG_MAXKEYLEN.
	MaxPassword = 80
)

// Neighbor describes one configured peer, or a range that peers may dial from.
type Neighbor struct {
	Name        string
	Prefix      netip.Prefix // A host prefix names one peer.
	ASN         uint32       // Zero accepts any ASN.
	LocalASN    uint32       // Zero uses the speaker's ASN.
	Password    string       // TCP MD5 (RFC 2385).
	Families    []bgp.Family
	Location    string // Where the router stands. Left empty, Places decides.
	Places      Places
	Addresses   []netip.Addr // Other addresses the router uses as next hop.
	AddPath     bool
	HoldTime    time.Duration
	Connect     bool // Dial the peer instead of waiting for it.
	Port        uint16
	TTLSecurity uint8 // GTSM hop count (RFC 5082). Zero disables it.
}

// Config is the full speaker configuration.
type Config struct {
	Listen    []netip.AddrPort
	RouterID  netip.Addr
	ASN       uint32
	Neighbors []Neighbor
}

// Validate reports configuration that cannot work.
func (c *Config) Validate() error {
	if !c.RouterID.Is4() {
		return errors.New("router_id must be an IPv4 address")
	}
	if c.ASN == 0 {
		return errors.New("asn is required")
	}
	seen := map[netip.Prefix]bool{}
	for i := range c.Neighbors {
		n := &c.Neighbors[i]
		if err := n.Validate(); err != nil {
			return fmt.Errorf("neighbor %s: %w", n.Prefix, err)
		}
		if seen[n.Prefix] {
			return fmt.Errorf("neighbor %s is configured twice", n.Prefix)
		}
		seen[n.Prefix] = true
	}
	return nil
}

// Validate reports a neighbor that cannot work.
func (n *Neighbor) Validate() error {
	if !n.Prefix.IsValid() {
		return errors.New("address is invalid")
	}
	if n.Connect && !n.Prefix.IsSingleIP() {
		return errors.New("connect needs a single address, not a range")
	}
	if len(n.Password) > MaxPassword {
		return fmt.Errorf("password is longer than %d bytes", MaxPassword)
	}
	if n.HoldTime != 0 && n.HoldTime < minHoldTime {
		return fmt.Errorf("hold time must be at least %s", minHoldTime)
	}
	if len(n.Families) == 0 {
		return errors.New("at least one address family is required")
	}
	return nil
}

func (n *Neighbor) holdTime() time.Duration {
	if n.HoldTime == 0 {
		return defaultHoldTime
	}
	return n.HoldTime
}

// About is what the operator says about a router. It can change without a
// session noticing.
type About struct {
	Location  string
	Addresses []string
}

// Describer is a handler that wants to know when About changes.
type Describer interface {
	Describe(source, router string, about About)
}

func (n *Neighbor) about() *About {
	return &About{Location: n.Location, Addresses: addressStrings(n.Addresses)}
}

// End says what is known about the routes of a session that ended.
type End uint8

const (
	// Broken means that nobody knows. The router may be back soon with the same
	// routes. That is also so when it said goodbye: a restart does.
	Broken End = iota
	// Gone means that the routes are gone, or not wanted any more.
	Gone
)

// Handler receives session and route activity. Calls for one peer are
// sequential; calls for different peers run concurrently. Blocking in a call
// applies backpressure to that peer's TCP session.
type Handler interface {
	PeerUp(peer *pb.Peer)
	PeerDown(peer *pb.Peer, reason string, end End)
	Update(peer *pb.Peer, attrs *pb.Attributes, routes []*pb.Route) error
	EndOfRib(peer *pb.Peer, family string)
}

// match picks the most specific neighbor entry covering an address.
func match(neighbors []Neighbor, addr netip.Addr) (Neighbor, bool) {
	best := -1
	for i := range neighbors {
		if neighbors[i].Prefix.Contains(addr) &&
			(best < 0 || neighbors[i].Prefix.Bits() > neighbors[best].Prefix.Bits()) {
			best = i
		}
	}
	if best < 0 {
		return Neighbor{}, false
	}
	return neighbors[best].at(addr), true
}

// Places tells where routers stand by the address they connect from.
type Places map[netip.Prefix]string

// Find returns the name for the most specific range that holds an address.
func (p Places) Find(addr netip.Addr) string {
	name, bits := "", -1
	for r, n := range p {
		if r.Contains(addr) && r.Bits() > bits {
			name, bits = n, r.Bits()
		}
	}
	return name
}

// at settles where the router with this address stands.
func (n Neighbor) at(addr netip.Addr) Neighbor {
	n.Location, n.Places = cmp.Or(n.Location, n.Places.Find(addr)), nil
	return n
}
