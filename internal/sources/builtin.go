package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxPaths = 40

// RIPEstat is the data of the RIPE NCC's Routing Information Service.
type RIPEstat struct {
	*Client
	Base string
}

// Info describes the source.
func (*RIPEstat) Info() SourceInfo {
	return SourceInfo{"ripestat", "RIPEstat", "Who announces a prefix, how much of the internet sees it, and the paths from the RIPE NCC's collectors", "stat.ripe.net"}
}

func (r *RIPEstat) ask(ctx context.Context, call string, q url.Values, into any) error {
	var a struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err := r.get(ctx, r.Base+"/data/"+call+"/data.json?"+q.Encode(), &a); err != nil {
		return err
	}
	if a.Status != "ok" {
		return errors.New("status " + a.Status)
	}
	if err := json.Unmarshal(a.Data, into); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	return nil
}

type seen struct {
	Peers int `json:"ris_peers_seeing"`
	Total int `json:"total_ris_peers"`
}

// LookupPrefix asks for the state of a prefix and the paths to it.
func (r *RIPEstat) LookupPrefix(ctx context.Context, p netip.Prefix) (*PublicPrefix, error) {
	q := url.Values{"resource": {p.String()}}
	var st struct {
		Resource string `json:"resource"`
		First    struct {
			Time string `json:"time"`
		} `json:"first_seen"`
		Visibility struct{ V4, V6 seen } `json:"visibility"`
		Origins    []struct {
			Origin  uint32   `json:"origin"`
			Objects []string `json:"route_objects"`
		} `json:"origins"`
		More []struct {
			Prefix netip.Prefix `json:"prefix"`
			Origin uint32       `json:"origin"`
		} `json:"more_specifics"`
	}
	if err := r.ask(ctx, "routing-status", q, &st); err != nil {
		return nil, err
	}
	v := st.Visibility.V4
	if p.Addr().Is6() {
		v = st.Visibility.V6
	}
	out := &PublicPrefix{Prefix: p, Routing: true, Origins: []PublicOrigin{}, MoreSpecific: []PublicOrigin{}, Paths: []PublicPath{}, Facts: []PublicFact{}, Seeing: v.Peers, Total: v.Total}
	if found, err := netip.ParsePrefix(st.Resource); err == nil {
		out.Prefix = found
	}
	if t, err := time.Parse("2006-01-02T15:04:05", st.First.Time); err == nil {
		out.FirstSeen = &t
	}
	for _, o := range st.Origins {
		out.Origins = append(out.Origins, PublicOrigin{ASN: o.Origin})
		where := "none"
		if len(o.Objects) > 0 {
			where = strings.Join(o.Objects, ", ")
		}
		out.Facts = append(out.Facts, PublicFact{fmt.Sprintf("Route object for AS%d", o.Origin), where})
	}
	for _, m := range st.More[:min(len(st.More), 100)] {
		out.MoreSpecific = append(out.MoreSpecific, PublicOrigin{m.Origin, m.Prefix})
	}
	var lg struct {
		RRCs []struct {
			RRC      string `json:"rrc"`
			Location string `json:"location"`
			Peers    []struct {
				Path   string       `json:"as_path"`
				Peer   string       `json:"peer"`
				Prefix netip.Prefix `json:"prefix"`
			} `json:"peers"`
		} `json:"rrcs"`
	}
	if err := r.ask(ctx, "looking-glass", q, &lg); err != nil {
		return out, nil //nolint:nilerr // the state alone is worth showing
	}
	// The status can be hours old. What the collectors hold now counts.
	had, origins, peers := map[string]bool{}, map[uint32]bool{}, 0
	for _, c := range lg.RRCs {
		for _, x := range c.Peers {
			if x.Prefix != out.Prefix {
				continue
			}
			peers++
			if n, err := strconv.ParseUint(x.Path[strings.LastIndex(x.Path, " ")+1:], 10, 32); err == nil {
				origins[uint32(n)] = true
			}
			if !had[x.Path] && len(out.Paths) < maxPaths {
				had[x.Path] = true
				out.Paths = append(out.Paths, PublicPath{c.RRC, c.Location, x.Peer, x.Path})
			}
		}
	}
	out.Seeing = peers
	out.Total = max(out.Total, out.Seeing)
	out.Origins = []PublicOrigin{}
	for _, n := range slices.Sorted(maps.Keys(origins)) {
		out.Origins = append(out.Origins, PublicOrigin{ASN: n})
	}
	return out, nil
}

// LookupAS asks for the state of a network.
func (r *RIPEstat) LookupAS(ctx context.Context, asn uint32) (*PublicAS, error) {
	var o struct {
		Holder    string `json:"holder"`
		Announced bool   `json:"announced"`
	}
	q := url.Values{"resource": {"AS" + strconv.FormatUint(uint64(asn), 10)}}
	if err := r.ask(ctx, "as-overview", q, &o); err != nil {
		return nil, err
	}
	state := "no"
	if o.Announced {
		state = "yes"
	}
	return &PublicAS{Name: o.Holder, Facts: []PublicFact{{"Announces prefixes", state}}}, nil
}

// RouteViews is the University of Oregon's collection of vantage points.
type RouteViews struct {
	*Client
	Base string
}

// Info describes the source.
func (*RouteViews) Info() SourceInfo {
	return SourceInfo{"routeviews", "Route Views", "Who announces a prefix and the paths from the collectors of the University of Oregon", "api.routeviews.org"}
}

// LookupPrefix asks for the paths to a prefix.
func (r *RouteViews) LookupPrefix(ctx context.Context, p netip.Prefix) (*PublicPrefix, error) {
	var a []struct {
		Prefix netip.Prefix `json:"prefix"`
		Origin uint32       `json:"origin_asn"`
		RPKI   string       `json:"rpki_state"`
		Peers  []struct {
			ASN       uint32 `json:"peer_asn"`
			Collector string `json:"collector"`
			Path      string `json:"as_path"`
		} `json:"reporting_peers"`
	}
	if err := r.get(ctx, r.Base+"/guest/prefix/"+p.String(), &a); err != nil {
		return nil, err
	}
	out := &PublicPrefix{Prefix: p, Routing: true, Origins: []PublicOrigin{}, MoreSpecific: []PublicOrigin{}, Paths: []PublicPath{}, Facts: []PublicFact{}}
	had := map[string]bool{}
	for _, x := range a {
		if x.Prefix != p {
			continue
		}
		if !slices.ContainsFunc(out.Origins, func(o PublicOrigin) bool { return o.ASN == x.Origin }) {
			out.Origins = append(out.Origins, PublicOrigin{ASN: x.Origin})
		}
		out.Seeing += len(x.Peers)
		if x.RPKI != "" {
			out.Facts = append(out.Facts, PublicFact{fmt.Sprintf("RPKI for AS%d", x.Origin), x.RPKI})
		}
		for _, y := range x.Peers {
			if !had[y.Path] && len(out.Paths) < maxPaths {
				had[y.Path] = true
				out.Paths = append(out.Paths, PublicPath{Collector: y.Collector, Peer: "AS" + strconv.FormatUint(uint64(y.ASN), 10), ASPath: y.Path})
			}
		}
	}
	return out, nil
}

// RDAP is the registration data of the regional internet registries.
type RDAP struct {
	*Client
	Base string
}

// Info describes the source.
func (*RDAP) Info() SourceInfo {
	return SourceInfo{"rdap", "Registries (RDAP)", "Who holds an address block or AS number, from the regional internet registries", "rdap.org, and the registry it names"}
}

type registration struct {
	Name    string `json:"name"`
	Handle  string `json:"handle"`
	Country string `json:"country"`
	Type    string `json:"type"`
	Port43  string `json:"port43"`
	Events  []struct {
		Action string `json:"eventAction"`
		Date   string `json:"eventDate"`
	} `json:"events"`
	Remarks []struct {
		Description []string `json:"description"`
	} `json:"remarks"`
}

func (r *registration) facts() []PublicFact {
	out := []PublicFact{}
	add := func(name, v string) {
		if v != "" {
			out = append(out, PublicFact{name, v[:min(len(v), 300)]})
		}
	}
	add("Registered as", r.Name)
	add("Block", r.Handle)
	add("Country", r.Country)
	add("Status", strings.ToLower(r.Type))
	if len(r.Remarks) > 0 {
		add("Description", strings.ToValidUTF8(strings.Join(r.Remarks[0].Description, ", "), ""))
	}
	for _, e := range r.Events {
		if e.Action == "registration" && len(e.Date) >= 10 {
			add("Since", e.Date[:10])
		}
	}
	add("Registry", strings.TrimPrefix(r.Port43, "whois."))
	return out
}

// LookupPrefix asks who holds a prefix.
func (r *RDAP) LookupPrefix(ctx context.Context, p netip.Prefix) (*PublicPrefix, error) {
	var x registration
	if err := r.get(ctx, r.Base+"/ip/"+p.String(), &x); err != nil {
		return nil, err
	}
	return &PublicPrefix{Prefix: p, Origins: []PublicOrigin{}, MoreSpecific: []PublicOrigin{}, Paths: []PublicPath{}, Facts: x.facts()}, nil
}

// LookupAS asks who holds an AS number.
func (r *RDAP) LookupAS(ctx context.Context, asn uint32) (*PublicAS, error) {
	var x registration
	if err := r.get(ctx, r.Base+"/autnum/"+strconv.FormatUint(uint64(asn), 10), &x); err != nil {
		return nil, err
	}
	return &PublicAS{x.Name, x.facts()}, nil
}

// PeeringDB is what networks say about themselves.
type PeeringDB struct {
	*Client
	Base string
}

// Info describes the source.
func (*PeeringDB) Info() SourceInfo {
	return SourceInfo{"peeringdb", "PeeringDB", "What a network says about itself: type, size, peering policy and where it is present", "www.peeringdb.com"}
}

// LookupAS asks for the entry of a network.
func (r *PeeringDB) LookupAS(ctx context.Context, asn uint32) (*PublicAS, error) {
	var a struct {
		Data []struct {
			Name    string `json:"name"`
			Website string `json:"website"`
			Type    string `json:"info_type"`
			Scope   string `json:"info_scope"`
			ASSet   string `json:"irr_as_set"`
			Policy  string `json:"policy_general"`
			V4      int    `json:"info_prefixes4"`
			V6      int    `json:"info_prefixes6"`
			IXs     int    `json:"ix_count"`
			Sites   int    `json:"fac_count"`
		} `json:"data"`
	}
	if err := r.get(ctx, r.Base+"/api/net?asn="+strconv.FormatUint(uint64(asn), 10), &a); err != nil {
		return nil, err
	}
	if len(a.Data) == 0 {
		return nil, ErrUnknown
	}
	d := &a.Data[0]
	out := &PublicAS{Name: d.Name, Facts: []PublicFact{}}
	for _, f := range []PublicFact{
		{"Type", d.Type}, {"Scope", d.Scope}, {"Peering policy", d.Policy}, {"AS set", d.ASSet}, {"Website", d.Website},
		{"Expected IPv4 prefixes", strconv.Itoa(d.V4)}, {"Expected IPv6 prefixes", strconv.Itoa(d.V6)},
		{"Exchanges", strconv.Itoa(d.IXs)}, {"Data centers", strconv.Itoa(d.Sites)},
	} {
		if f.Value != "" && f.Value != "0" {
			out.Facts = append(out.Facts, f)
		}
	}
	return out, nil
}
