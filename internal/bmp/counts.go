package bmp

import (
	"encoding/binary"
	"slices"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobmp "github.com/osrg/gobgp/v4/pkg/packet/bmp"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// Counter is a handler that wants to know what routers count themselves.
type Counter interface {
	Counts(peer *pb.Peer, counts []*pb.RouterCount)
}

// The kinds of counts, besides those that say why updates were dropped.
const (
	countTable = "table" // Routes in the table itself.
	countUsed  = "used"  // Routes of a neighbor in the routing table.
)

var dropped = map[uint16]string{
	gobmp.BMP_STAT_TYPE_REJECTED:                            "rejected",
	gobmp.BMP_STAT_TYPE_INV_UPDATE_DUE_TO_CLUSTER_LIST_LOOP: "cluster-loop",
	gobmp.BMP_STAT_TYPE_INV_UPDATE_DUE_TO_AS_PATH_LOOP:      "as-loop",
	gobmp.BMP_STAT_TYPE_INV_UPDATE_DUE_TO_ORIGINATOR_ID:     "originator-loop",
	gobmp.BMP_STAT_TYPE_INV_UPDATE_DUE_TO_AS_CONFED_LOOP:    "confederation-loop",
}

// sizes says which table a size is about.
var sizes = map[uint16]string{
	gobmp.BMP_STAT_TYPE_ADJ_RIB_IN:                           "adj-in-pre",
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN:              "adj-in-pre",
	gobmp.BMP_STAT_TYPE_LOC_RIB:                              locRIB,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_LOC_RIB:                 locRIB,
	gobmp.BMP_STAT_TYPE_ADJ_RIB_OUT_PRE_POLICY:               "adj-out-pre",
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_OUT_PRE_POLICY:  "adj-out-pre",
	gobmp.BMP_STAT_TYPE_ADJ_RIB_OUT_POST_POLICY:              "adj-out-post",
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_OUT_POST_POLICY: "adj-out-post",
	gobmp.BMP_STAT_TYPE_ADJ_RIB_IN_PRE_POLICY:                "adj-in-pre",
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN_PRE_POLICY:   "adj-in-pre",
	gobmp.BMP_STAT_TYPE_ADJ_RIB_IN_POST_POLICY:               "adj-in-post",
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN_POST_POLICY:  "adj-in-post",
}

// perFamily holds the types that count one family.
var perFamily = map[uint16]bool{
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN:              true,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_LOC_RIB:                 true,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_OUT_PRE_POLICY:  true,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_OUT_POST_POLICY: true,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN_PRE_POLICY:   true,
	gobmp.BMP_STAT_TYPE_PER_AFI_SAFI_ADJ_RIB_IN_POST_POLICY:  true,
}

// statistics passes on what the router counted. One report can be about
// several tables of a neighbor.
func (m *monitor) statistics(key ribKey, body []byte) {
	to, ok := m.handler.(Counter)
	if !ok || len(body) < 4 {
		return
	}
	views := map[string]*rib{}
	var first string
	for k, r := range m.ribs {
		if k.addr == key.addr && k.dist == key.dist {
			views[k.rib] = r
			if first == "" || k.rib < first {
				first = k.rib
			}
		}
	}
	if len(views) == 0 {
		return
	}
	about := key.rib
	if views[about] == nil {
		about = first
	}
	counts := map[string][]*pb.RouterCount{}
	for body = body[4:]; len(body) >= 4; {
		typ, n := binary.BigEndian.Uint16(body), int(binary.BigEndian.Uint16(body[2:]))
		if len(body) < 4+n {
			break
		}
		c, table := count(typ, body[4:4+n])
		body = body[4+n:]
		switch {
		case c == nil:
			continue
		case table == locRIB && key.rib != locRIB:
			c.Kind, table = countUsed, about
		case table == "":
			table = about
		}
		if views[table] == nil {
			continue
		}
		// One that comes twice replaces the one before, so there are never many.
		same := func(x *pb.RouterCount) bool { return x.GetKind() == c.GetKind() && x.GetFamily() == c.GetFamily() }
		if i := slices.IndexFunc(counts[table], same); i >= 0 {
			counts[table][i] = c
		} else {
			counts[table] = append(counts[table], c)
		}
	}
	for table, cs := range counts {
		to.Counts(views[table].peer, cs)
	}
}

// count reads one statistic and says which table it is the size of, if any. It
// returns nothing for those that are not shown or make no sense.
func count(typ uint16, value []byte) (c *pb.RouterCount, table string) {
	if kind := dropped[typ]; kind != "" && len(value) == 4 {
		return &pb.RouterCount{Kind: kind, Value: uint64(binary.BigEndian.Uint32(value))}, ""
	}
	table = sizes[typ]
	switch {
	case table == "":
	case !perFamily[typ] && len(value) == 8:
		return &pb.RouterCount{Kind: countTable, Value: binary.BigEndian.Uint64(value)}, table
	case perFamily[typ] && len(value) == 11:
		if name, ok := bgpdecode.FamilyName(bgp.NewFamily(binary.BigEndian.Uint16(value), value[2])); ok {
			return &pb.RouterCount{Kind: countTable, Family: name, Value: binary.BigEndian.Uint64(value[3:])}, table
		}
	}
	return nil, ""
}
