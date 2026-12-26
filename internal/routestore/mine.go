package routestore

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Mine narrows a search for anomalies to the operator's own routes: those that
// come from their networks or lie in their prefixes. Nil means all routes.
type Mine struct {
	Networks []ASNs
	Prefixes []netip.Prefix
}

// inside tells whether a route lies in one of the prefixes. A lookup for each
// length in use costs the same for ten prefixes and for thousands.
func (q *query) inside(prefixes []netip.Prefix) string {
	type length struct {
		v4   bool
		bits int
	}
	by := map[length][]string{}
	for _, p := range prefixes {
		p = p.Masked()
		l := length{p.Addr().Is4(), p.Bits()}
		by[l] = append(by[l], "'"+mapped(p.Addr()).String()+"'")
	}
	out := append(make([]string, 0, 1+len(by)), "0")
	for l, addrs := range by {
		slices.Sort(addrs)
		family, from := "ipv6-unicast", 0
		if l.v4 {
			family, from = "ipv4-unicast", 96
		}
		out = append(out, fmt.Sprintf("(family = '%s' AND prefix_len >= %d AND tupleElement(IPv6CIDRToRange(prefix_addr, toUInt8(%d)), 1) IN %s)",
			family, l.bits, from+l.bits, q.arg("Array(IPv6)", addresses(addrs))))
	}
	slices.Sort(out[1:])
	return "(" + strings.Join(out, " OR ") + ")"
}

// addresses writes an array the way parameters are read.
type addresses []string

func (a addresses) String() string { return "[" + strings.Join(a, ",") + "]" }

// mine tells whether an event is about the operator's own route. What has no AS
// path comes from inside the network, and so do VPN routes. A withdrawal says
// nothing about the origin.
func (q *query) mine(s *Mine) string {
	if s == nil {
		return "1"
	}
	return "(family NOT IN ('ipv4-unicast', 'ipv6-unicast') OR (withdrawn = 0 AND (as_path = '' OR " + oneOf("origin_as", s.Networks) + ")) OR " + q.inside(s.Prefixes) + ")"
}

// touches tells whether a change of origin is about the operator's networks.
func (q *query) touches(s *Mine) string {
	if s == nil {
		return "1"
	}
	return "(" + oneOf("origin", s.Networks) + " OR arrayExists(k -> " + oneOf("k", s.Networks) + ", known) OR " + q.inside(s.Prefixes) + ")"
}

// by tells whether a network is one of the operator's.
func (s *Mine) by(column string) string {
	if s == nil {
		return "1"
	}
	return oneOf(column, s.Networks)
}

// passed tells whether one of the operator's networks passed a route on, rather
// than being the first or last to have it.
func (s *Mine) passed() string {
	if s == nil {
		return "1"
	}
	return "arrayExists(k -> " + oneOf("k", s.Networks) + ", " + beyond("as_path_asns", s.Networks) + ")"
}

// beyond is an AS path without the operator's own networks in front, which
// every route has where several AS numbers are in use.
func beyond(path string, own []ASNs) string {
	return "arraySlice(arrayCompact(" + path + "), greatest(1, arrayFirstIndex(k -> NOT " + oneOf("k", own) + ", arrayCompact(" + path + "))))"
}
