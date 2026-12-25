// Package peerid derives the stable identifier of a monitored RIB.
package peerid

import (
	"fmt"
	"strings"

	"github.com/cespare/xxhash/v2"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// Assign sets the peer's ID from the fields that identify it across session
// restarts. The collector's own name is not included; every table that stores a
// peer ID stores the collector next to it.
func Assign(p *pb.Peer) {
	key := strings.Join([]string{p.GetSource(), p.GetRouter(), p.GetAddress(), p.GetDistinguisher(), p.GetRib()}, "|")
	p.Id = fmt.Sprintf("%016x", xxhash.Sum64String(key))
}
