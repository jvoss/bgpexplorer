// Package search parses the query language of the search box and the API.
//
// A query is a list of terms separated by spaces; all must match. A term is a
// bare value whose kind is recognized (address, prefix, AS number, MAC, ESI,
// community, family) or key:value. Quote values that contain spaces.
package search

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rtarget"
)

// MaxLength bounds a query, and MaxTerms the work it can ask for.
const (
	MaxLength = 1000
	MaxTerms  = 20
)

// Error is a problem with the query text that its author can fix.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func bad(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// ErrUnknownVRF is returned by a lookup for a name not in the catalog.
var ErrUnknownVRF = errors.New("unknown VRF")

// ErrUnknownLocation is returned by a lookup for a place without routers.
var ErrUnknownLocation = errors.New("unknown location")

// Lookup resolves the names a query may use.
type Lookup struct {
	VRF      func(name string) (routestore.VRF, error)
	Reported func() (bool, error)                // Whether routers report VRFs over BMP.
	Location func(name string) ([]string, error) // Addresses of the routers there.
}

// Catalog looks names up in the metadata store.
func Catalog(ctx context.Context, m *metastore.Store) Lookup {
	return Lookup{
		VRF:      func(name string) (routestore.VRF, error) { return FindVRF(ctx, m, name) },
		Reported: func() (bool, error) { return m.AnyTables(ctx) },
		Location: func(name string) ([]string, error) {
			rs, err := m.RoutersAt(ctx, name)
			if err == nil && len(rs) == 0 {
				err = ErrUnknownLocation
			}
			return rs, err
		},
	}
}

// FindVRF looks for a VRF in the catalog, and among those that routers report.
// One name means one VRF.
func FindVRF(ctx context.Context, m *metastore.Store, name string) (routestore.VRF, error) {
	v, err := m.VRFByName(ctx, name)
	unknown := errors.Is(err, metastore.ErrNotFound)
	if err != nil && !unknown {
		return routestore.VRF{}, fmt.Errorf("find VRF: %w", err)
	}
	ts, err := m.TablesNamed(ctx, name)
	if err != nil {
		return routestore.VRF{}, fmt.Errorf("find reported VRF: %w", err)
	}
	if unknown && len(ts) == 0 {
		return routestore.VRF{}, ErrUnknownVRF
	}
	out := routestore.VRF{Targets: v.Import}
	for _, t := range ts {
		out.Tables = append(out.Tables, routestore.Table(t))
	}
	return out, nil
}

var (
	esiPattern       = regexp.MustCompile(`^(?i)[0-9a-f]{2}(:[0-9a-f]{2}){9}$`)
	communityPattern = regexp.MustCompile(`^\d+:\d+(:\d+)?$`)
	asnPattern       = regexp.MustCompile(`^(?i)as\d+(\.\d+)?$`)
)

// Parse turns a query into a filter.
func Parse(text string, names Lookup) (*routestore.Filter, error) {
	f := &routestore.Filter{}
	if len(text) > MaxLength {
		return nil, bad("The query is longer than %d characters.", MaxLength)
	}
	terms, err := split(text)
	if err != nil {
		return nil, err
	}
	if len(terms) > MaxTerms {
		return nil, bad("The query has more than %d terms.", MaxTerms)
	}
	var tables []string
	once := map[string]string{}
	for _, t := range terms {
		key, value, ok := strings.Cut(t, ":")
		set, known := keys[strings.ToLower(key)]
		if !ok || !known {
			if key, err = kind(t); err != nil {
				return nil, err
			}
			set, value = keys[key], t
		}
		key, value = strings.ToLower(key), strings.Trim(value, `"`)
		if value == "" {
			return nil, bad("%s: needs a value.", key)
		}
		// A route has one of these, so two different ones never match together.
		if _, text := routestore.TextColumns[key]; text || slices.Contains(single, key) {
			if v, used := once[key]; used && v != value {
				return nil, bad("Use %s: only once. Every term must match.", key)
			}
			once[key] = value
		}
		switch key {
		case "vrf":
			if err := inVRF(f, value, names.VRF); err != nil {
				return nil, err
			}
			continue
		case "location":
			if err := atLocation(f, value, names.Location); err != nil {
				return nil, err
			}
			continue
		}
		if key == "table" {
			if tables, err = table(f, strings.ToLower(value), names); err != nil {
				return nil, err
			}
			continue
		}
		if err := set(f, value); err != nil {
			return nil, err
		}
	}
	return f, limit(f, tables)
}

var single = []string{"rd", "nlri", "collector", "router", "peer", "rib", "nh", "origin", "path", "label", "vni", "type", "mac", "esi"}

// tableFamilies names the kinds of tables that people think in.
var tableFamilies = map[string][]string{
	"global": {"ipv4-unicast", "ipv6-unicast", "ipv4-labeled", "ipv6-labeled"},
	"vpn":    {"vpnv4", "vpnv6", "l2vpn-evpn"}, // EVPN carries IP prefixes of VRFs too.
	"evpn":   {"l2vpn-evpn", "l2vpn-vpls"},
}

// table picks a kind of table and returns its families. Without any, they do
// not tell.
func table(f *routestore.Filter, name string, names Lookup) ([]string, error) {
	families, ok := tableFamilies[name]
	if !ok {
		return nil, bad("%q is not a table. Use global, vpn or evpn.", name)
	}
	f.Global = name == "global"
	if name != "vpn" || names.Reported == nil {
		return families, nil
	}
	// Routers report VRFs in the families of the global table. To look there is
	// slow, so only where there are any.
	some, err := names.Reported()
	if err != nil || !some {
		return families, err
	}
	f.InVRF = true
	return nil, nil
}

func limit(f *routestore.Filter, tables []string) error {
	if tables == nil {
		return nil
	}
	if len(f.Families) == 0 {
		f.Families = tables
		return nil
	}
	f.Families = slices.DeleteFunc(f.Families, func(v string) bool { return !slices.Contains(tables, v) })
	if len(f.Families) == 0 {
		return bad("That table does not hold routes of this family.")
	}
	return nil
}

func split(text string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range text {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case !quoted && (r == ' ' || r == '\t' || r == '\n'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	if quoted {
		return nil, bad("A quotation mark is not closed.")
	}
	flush()
	return out, nil
}

func atLocation(f *routestore.Filter, name string, routers func(string) ([]string, error)) error {
	rs, err := routers(name)
	if errors.Is(err, ErrUnknownLocation) {
		return bad("No router is at a location named %q.", name)
	}
	if err != nil {
		return err
	}
	f.Routers = append(f.Routers, rs...)
	return nil
}

// withTargets wants one of the targets. A second term wants one of its own too.
func withTargets(f *routestore.Filter, rts []string) {
	if len(f.RouteTargets) == 0 {
		f.RouteTargets = rts
		return
	}
	f.MoreTargets = append(f.MoreTargets, rts)
}

func inVRF(f *routestore.Filter, name string, vrf func(string) (routestore.VRF, error)) error {
	v, err := vrf(name)
	if errors.Is(err, ErrUnknownVRF) {
		return bad("There is no VRF named %q.", name)
	}
	if err != nil {
		return err
	}
	switch {
	case len(v.Tables) > 0:
		f.VRFs = append(f.VRFs, v)
	case len(v.Targets) == 0:
		return bad("VRF %q has no import route targets.", name)
	default:
		withTargets(f, v.Targets)
	}
	return nil
}

// attributeTypes lets people search for attributes by name.
var attributeTypes = map[string]uint8{"otc": 35, "tunnel": 23, "dpath": 36, "attrset": 128, "ls": 29, "bgpsec": 33, "bier": 41, "ext6": 25}

// attribute reads attr:med, attr:otc, attr:35 or attr:35=0000fde8.
func attribute(f *routestore.Filter, v string) error {
	name, raw, valued := strings.Cut(strings.ToLower(v), "=")
	if _, ok := routestore.Presence[name]; ok && !valued {
		f.Present = append(f.Present, name)
		return nil
	}
	typ, ok := attributeTypes[name]
	if !ok {
		n, err := strconv.ParseUint(name, 10, 8)
		if err != nil {
			return bad("%q is not an attribute. Use a type number such as attr:35, attr:other for all unusual ones, or one of %s.", v,
				strings.Join(slices.Sorted(maps.Keys(routestore.Presence)), ", "))
		}
		typ = uint8(n)
	}
	raw = strings.TrimPrefix(raw, "0x")
	if strings.Trim(raw, "0123456789abcdef") != "" {
		return bad("The value after = must be hexadecimal, for example attr:35=0000fde8.")
	}
	f.Raw = append(f.Raw, routestore.RawAttribute{Type: typ, Hex: raw})
	return nil
}

// compare reads med:100, med:>100 or med:<=100.
func compare(column string) setter {
	return func(f *routestore.Filter, v string) error {
		n := strings.TrimLeft(v, "<>=")
		op := v[:len(v)-len(n)]
		if op == "" {
			op = "="
		}
		x, err := strconv.ParseUint(n, 10, 64)
		if err != nil || !slices.Contains([]string{"=", "<", ">", "<=", ">="}, op) {
			return bad("%q is not a number to compare with. Use a form like %s:100 or %s:>100.", v, column, column)
		}
		f.Numbers = append(f.Numbers, routestore.Comparison{Column: column, Op: op, Value: x})
		return nil
	}
}

func equals(column string) setter {
	return func(f *routestore.Filter, v string) error {
		if f.Texts == nil {
			f.Texts = map[string]string{}
		}
		f.Texts[column] = strings.ToLower(v)
		return nil
	}
}

func init() { //nolint:gochecknoinits // the setters are made from the store's list of columns
	keys["attr"] = attribute
	for c := range routestore.NumberColumns {
		keys[c] = compare(c)
	}
	for c := range routestore.TextColumns {
		keys[c] = equals(c)
	}
}

type setter func(*routestore.Filter, string) error

var keys = map[string]setter{
	"prefix":   prefix(routestore.MatchExact),
	"within":   prefix(routestore.MatchLonger),
	"covering": prefix(routestore.MatchCovers),
	"lookup":   prefix(routestore.MatchLongest),
	"family": func(f *routestore.Filter, v string) error {
		if _, err := bgpdecode.ParseFamily(v); err != nil {
			return bad("%q is not an address family. Known families: %s.", v, strings.Join(bgpdecode.AllFamilies(), ", "))
		}
		f.Families = append(f.Families, v)
		return nil
	},
	"rt": func(f *routestore.Filter, v string) error {
		rt, err := rtarget.Parse(v)
		if err != nil {
			return bad("%q is not a route target. Use a form like 65000:100.", v)
		}
		withTargets(f, []string{rt})
		return nil
	},
	"rd": func(f *routestore.Filter, v string) error {
		rd, err := rtarget.Parse(v)
		if err != nil {
			return bad("%q is not a route distinguisher. Use a form like 65000:100 or 10.0.0.1:100.", v)
		}
		f.AnyRD = rd
		return nil
	},
	"vrf":       nil, // Handled by inVRF, which needs the catalog.
	"location":  nil, // Handled by atLocation, likewise.
	"table":     nil, // Handled by limit, once every family is known.
	"nlri":      text(func(f *routestore.Filter) *string { return &f.NLRI }),
	"collector": text(func(f *routestore.Filter) *string { return &f.Collector }),
	"router":    text(func(f *routestore.Filter) *string { return &f.Router }),
	"peer":      text(func(f *routestore.Filter) *string { return &f.Peer }),
	"rib":       text(func(f *routestore.Filter) *string { return &f.RIB }),
	"nh": func(f *routestore.Filter, v string) error {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return bad("%q is not an IP address.", v)
		}
		f.NextHop = a.String()
		return nil
	},
	"origin": func(f *routestore.Filter, v string) error {
		n, err := rtarget.ParseASN(v)
		if err != nil {
			return bad("%q is not an AS number.", v)
		}
		f.OriginAS = &n
		return nil
	},
	"as": func(f *routestore.Filter, v string) error {
		n, err := rtarget.ParseASN(v)
		if err != nil {
			return bad("%q is not an AS number.", v)
		}
		f.ASNs = append(f.ASNs, n)
		return nil
	},
	"path": func(f *routestore.Filter, v string) error {
		// ClickHouse uses RE2 as Go does, so this catches what it would reject.
		if _, err := regexp.Compile(v); err != nil {
			return bad("%q is not a valid regular expression.", v)
		}
		f.ASPath = v
		return nil
	},
	"community": func(f *routestore.Filter, v string) error {
		f.Communities = append(f.Communities, v)
		return nil
	},
	"label": label, "vni": label,
	"type": func(f *routestore.Filter, v string) error {
		n, err := strconv.ParseUint(v, 10, 8)
		if err != nil || n == 0 {
			return bad("%q is not an EVPN route type. Use a number such as 2.", v)
		}
		f.EVPNType = uint8(n)
		return nil
	},
	"mac": func(f *routestore.Filter, v string) error {
		m, err := net.ParseMAC(v)
		if err != nil || len(m) != 6 {
			return bad("%q is not a MAC address.", v)
		}
		f.MAC = m.String()
		return nil
	},
	"esi": func(f *routestore.Filter, v string) error {
		if !esiPattern.MatchString(v) {
			return bad("%q is not an Ethernet segment identifier. Use ten octets separated by colons.", v)
		}
		f.ESI = strings.ToLower(v)
		return nil
	},
}

func text(field func(*routestore.Filter) *string) setter {
	return func(f *routestore.Filter, v string) error {
		*field(f) = v
		return nil
	}
}

func label(f *routestore.Filter, v string) error {
	n, err := strconv.ParseUint(v, 10, 24)
	if err != nil {
		return bad("%q is not a label or VNI.", v)
	}
	l := uint32(n)
	f.Label = &l
	return nil
}

func prefix(m routestore.Match) setter {
	return func(f *routestore.Filter, v string) error {
		p, err := parsePrefix(v)
		if err != nil {
			return bad("%q is not an IP address or prefix.", v)
		}
		if f.Prefix.IsValid() {
			return bad("Search for one address or prefix at a time.")
		}
		f.Prefix, f.Match = p, m
		return nil
	}
}

func parsePrefix(v string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(v); err == nil {
		a = a.Unmap().WithZone("")
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return p, fmt.Errorf("parse prefix: %w", err)
	}
	return p.Masked(), nil
}

// kind recognizes a value without a key.
func kind(t string) (string, error) {
	if _, err := netip.ParseAddr(t); err == nil {
		return "lookup", nil
	}
	if _, err := netip.ParsePrefix(t); err == nil {
		return "prefix", nil
	}
	if m, err := net.ParseMAC(t); err == nil && len(m) == 6 {
		return "mac", nil
	}
	switch {
	case asnPattern.MatchString(t):
		return "as", nil
	case esiPattern.MatchString(t):
		return "esi", nil
	case communityPattern.MatchString(t):
		return "community", nil
	}
	if _, err := bgpdecode.ParseFamily(t); err == nil {
		return "family", nil
	}
	return "", bad("%q is not recognized. Search by address, prefix, AS number, MAC or community, or use a term such as rt:65000:100.", t)
}
