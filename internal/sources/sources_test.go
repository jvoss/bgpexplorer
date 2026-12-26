package sources_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/sources"
)

var pfx = netip.MustParsePrefix

type policy struct {
	set metastore.LookupPolicy
	err error
}

func (p *policy) LookupPolicy(context.Context) (metastore.LookupPolicy, error) {
	return p.set, p.err
}

type fake struct {
	asked atomic.Int32
	last  atomic.Value
	f     func() error
}

func (*fake) Info() sources.SourceInfo { return sources.SourceInfo{Name: "fake", Title: "Fake"} }

func (f *fake) LookupPrefix(_ context.Context, p netip.Prefix) (*sources.PublicPrefix, error) {
	f.asked.Add(1)
	f.last.Store(p.String())
	return &sources.PublicPrefix{Prefix: p}, f.f()
}

func TestPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"1.1.1.0/24": true, "10.0.0.0/8": false, "10.1.2.3/32": false, "0.0.0.0/0": false, "8.0.0.0/5": false, "100.64.1.0/24": false, "172.32.0.0/16": true,
		"192.168.1.0/24": false, "239.1.1.1/32": false, "2606:4700::/32": true, "fd00::/8": false, "2001:db8:1::/48": false, "::/0": false, "2000::/3": false, "fe80::1/128": false, "::ffff:1.1.1.1/128": false,
	} {
		assert.Equal(t, want, sources.Public(pfx(s)), s)
	}
}

func TestPolicyKeepsQuestionsInside(t *testing.T) {
	f := &fake{f: func() error { return nil }}
	p := &policy{}
	set := sources.NewSet([]sources.Source{f}, p, prometheus.NewRegistry())
	ask := func(s string) string {
		t.Helper()
		as, err := set.Prefix(t.Context(), pfx(s))
		require.NoError(t, err)
		if len(as) == 0 {
			return "nobody"
		}
		return as[0].State
	}
	assert.Equal(t, "nobody", ask("1.1.1.1/32"), "off until somebody turns it on")
	p.set.Enabled = []string{"fake"}
	assert.Equal(t, sources.Refused, ask("10.0.0.1/32"))
	assert.Equal(t, sources.Refused, ask("0.0.0.0/0"), "contains private space")
	assert.Equal(t, sources.Refused, ask("::ffff:10.0.0.1/128"), "no way around through IPv6 notation")
	as, err := set.Prefix(t.Context(), netip.Prefix{})
	require.NoError(t, err)
	assert.Equal(t, sources.Refused, as[0].State, "what cannot be read is not sent")
	assert.Zero(t, f.asked.Load())
	assert.Equal(t, sources.Answered, ask("1.1.1.77/32"))
	assert.Equal(t, "1.1.1.0/24", f.last.Load(), "the exact host stays inside")
	assert.Equal(t, sources.Answered, ask("1.1.1.78/32"))
	assert.Equal(t, int32(1), f.asked.Load(), "remembered")

	p.set.Ranges = []netip.Prefix{pfx("8.8.0.0/16"), pfx("9.9.9.9/32"), pfx("10.0.0.0/8")}
	assert.Equal(t, sources.Refused, ask("1.1.1.1/32"), "outside of the ranges, even if remembered")
	assert.Equal(t, sources.Answered, ask("8.8.8.8/32"))
	assert.Equal(t, sources.Refused, ask("9.9.9.9/32"), "what would be sent is wider than allowed")
	assert.Equal(t, sources.Refused, ask("10.0.0.0/24"), "a range does not switch private space on")
	p.set.AllowPrivate = true
	assert.Equal(t, sources.Answered, ask("10.0.0.0/24"))

	p.err = errors.New("down")
	_, err = set.Prefix(t.Context(), pfx("1.1.1.1/32"))
	require.Error(t, err, "without a policy nothing is asked")
}

func TestTroubleStaysContained(t *testing.T) {
	p := &policy{set: metastore.LookupPolicy{Enabled: []string{"fake"}}}
	for want, f := range map[string]func() error{
		sources.Failed:  func() error { panic("nonsense") },
		sources.Unknown: func() error { return sources.ErrUnknown },
	} {
		as, err := sources.NewSet([]sources.Source{&fake{f: f}}, p, prometheus.NewRegistry()).Prefix(t.Context(), pfx("1.1.1.0/24"))
		require.NoError(t, err)
		assert.Equal(t, want, as[0].State)
		assert.Nil(t, as[0].Prefix)
	}
	hang := make(chan struct{})
	defer close(hang)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	as, err := sources.NewSet([]sources.Source{&fake{f: func() error { <-hang; return nil }}}, p, prometheus.NewRegistry()).Prefix(ctx, pfx("1.1.1.0/24"))
	require.NoError(t, err)
	assert.Equal(t, sources.Failed, as[0].State)
}

func serve(t *testing.T, answers map[string]string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.URL.Path]
		switch {
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		case a == "busy":
			w.WriteHeader(http.StatusTooManyRequests)
		case a == "broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(a))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestBuiltinSources(t *testing.T) {
	s := serve(t, map[string]string{
		"/data/routing-status/data.json": `{"status":"ok","data":{"resource":"1.1.1.0/24","first_seen":{"time":"2001-11-14T00:00:00"},"visibility":{"v4":{"ris_peers_seeing":3,"total_ris_peers":4}},
			"origins":[{"origin":13335,"route_objects":["RADB"]},{"origin":7,"route_objects":[]}],"more_specifics":[{"prefix":"1.1.1.128/25","origin":666}]}}`,
		"/data/looking-glass/data.json": `{"status":"ok","data":{"rrcs":[{"rrc":"RRC01","location":"London, GB","peers":[{"as_path":"1 13335","peer":"5.5.5.5","prefix":"1.1.1.0/24"},
			{"as_path":"1 13335","peer":"5.5.5.6","prefix":"1.1.1.0/24"},{"as_path":"9 9","peer":"5.5.5.7","prefix":"1.0.0.0/8"}]}]}}`,
		"/data/as-overview/data.json": `{"status":"ok","data":{"holder":"CLOUDFLARENET","announced":true}}`,
		"/guest/prefix/1.1.1.0/24":    `[{"prefix":"1.1.1.0/24","origin_asn":13335,"rpki_state":"valid","reporting_peers":[{"peer_asn":1,"collector":"amsix","as_path":"1 13335"},{"peer_asn":2,"collector":"amsix","as_path":"1 13335"}]}]`,
		"/ip/1.1.1.0/24":              `{"name":"APNIC-LABS","country":"AU","type":"ASSIGNED PORTABLE","port43":"whois.apnic.net","events":[{"eventAction":"registration","eventDate":"2011-08-10T23:12:35Z"}],"remarks":[{"description":["a","b"]}]}`,
		"/autnum/13335":               `{"name":"CLOUDFLARENET"}`,
		"/api/net":                    `{"data":[{"name":"Cloudflare","info_type":"Content","ix_count":357}]}`,
	})
	c := &sources.Client{HTTP: s.Client()}
	p := pfx("1.1.1.0/24")

	ripe := &sources.RIPEstat{Client: c, Base: s.URL}
	x, err := ripe.LookupPrefix(t.Context(), p)
	require.NoError(t, err)
	assert.Equal(t, []sources.PublicOrigin{{ASN: 13335}}, x.Origins, "what collectors hold now, not the older status")
	assert.Equal(t, 2, x.Seeing)
	assert.Equal(t, 4, x.Total)
	assert.Equal(t, []sources.PublicOrigin{{ASN: 666, Prefix: pfx("1.1.1.128/25")}}, x.MoreSpecific)
	assert.Len(t, x.Paths, 1, "equal paths once")
	assert.Equal(t, 2001, x.FirstSeen.Year())
	as, err := ripe.LookupAS(t.Context(), 13335)
	require.NoError(t, err)
	assert.Equal(t, "CLOUDFLARENET", as.Name)

	x, err = (&sources.RouteViews{Client: c, Base: s.URL}).LookupPrefix(t.Context(), p)
	require.NoError(t, err)
	assert.Equal(t, 2, x.Seeing)
	assert.Equal(t, []sources.PublicFact{{Name: "RPKI for AS13335", Value: "valid"}}, x.Facts)

	rdap := &sources.RDAP{Client: c, Base: s.URL}
	x, err = rdap.LookupPrefix(t.Context(), p)
	require.NoError(t, err)
	assert.Contains(t, x.Facts, sources.PublicFact{Name: "Registry", Value: "apnic.net"})
	assert.Contains(t, x.Facts, sources.PublicFact{Name: "Since", Value: "2011-08-10"})
	assert.False(t, x.Routing)
	as, err = rdap.LookupAS(t.Context(), 13335)
	require.NoError(t, err)
	assert.Equal(t, "CLOUDFLARENET", as.Name)

	as, err = (&sources.PeeringDB{Client: c, Base: s.URL}).LookupAS(t.Context(), 13335)
	require.NoError(t, err)
	assert.Equal(t, []sources.PublicFact{{Name: "Type", Value: "Content"}, {Name: "Exchanges", Value: "357"}}, as.Facts)

	for body, want := range map[string]string{"busy": "slow down", "broken": "500", "nonsense": "read"} {
		bad := serve(t, map[string]string{"/api/net": body, "/data/as-overview/data.json": `{"status":"error"}`})
		_, err = (&sources.PeeringDB{Client: c, Base: bad.URL}).LookupAS(t.Context(), 1)
		require.ErrorContains(t, err, want)
		_, err = (&sources.RIPEstat{Client: c, Base: bad.URL}).LookupAS(t.Context(), 1)
		require.ErrorContains(t, err, "status error")
		_, err = (&sources.RDAP{Client: c, Base: bad.URL}).LookupAS(t.Context(), 1)
		require.ErrorIs(t, err, sources.ErrUnknown)
	}
	irr := &sources.IRRExplorer{Client: c, Base: serve(t, map[string]string{
		"/api/prefixes/prefix/1.1.1.0/24": `[{"prefix":"1.1.1.0/24","bgpOrigins":[13335],"irrRoutes":{"RADB":[{"asn":13335},{"asn":13335},{"asn":7}]},"messages":[{"text":"Everything looks good"}]}]`,
		"/api/prefixes/prefix/1.1.2.0/24": `[{"prefix":"1.1.2.0/24","irrRoutes":{}}]`, "/api/prefixes/prefix/1.1.3.0/24": `[]`}).URL}
	x, err = irr.LookupPrefix(t.Context(), p)
	require.NoError(t, err)
	assert.Equal(t, []sources.PublicFact{{Name: "Route object in RADB", Value: "AS13335, AS7"}, {Name: "Verdict", Value: "Everything looks good"}}, x.Facts)
	x, err = irr.LookupPrefix(t.Context(), pfx("1.1.2.0/24"))
	require.NoError(t, err)
	assert.Equal(t, "none", x.Facts[0].Value)
	_, err = irr.LookupPrefix(t.Context(), pfx("1.1.3.0/24"))
	require.ErrorIs(t, err, sources.ErrUnknown)

	names := map[string]bool{}
	for _, b := range sources.Builtin() {
		i := b.Info()
		assert.False(t, names[i.Name], "names are unique")
		names[i.Name] = true
		assert.NotEmpty(t, i.About)
		assert.NotEmpty(t, i.Host)
	}
}

func TestRISLive(t *testing.T) {
	asked := make(chan string, 2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for range 2 {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			asked <- string(b)
		}
		for _, m := range []string{
			`{"type":"ris_message","data":{"timestamp":1700000000.5,"peer":"5.5.5.5","peer_asn":"64","host":"rrc21.ripe.net","path":[64,[1,2],13335],"announcements":[{"next_hop":"5.5.5.5","prefixes":["1.1.1.0/24","1.1.1.128/25"]}],"withdrawals":["1.1.1.64/26"]}}`,
			`{"type":"ris_message","data":{"timestamp":"what"}}`,
			`{"type":"ris_error","data":{"message":"enough"}}`,
		} {
			_ = c.Write(r.Context(), websocket.MessageText, []byte(m))
		}
	}))
	defer s.Close()
	var got []string
	live := &sources.RISLive{URL: "ws" + strings.TrimPrefix(s.URL, "http")}
	err := live.Follow(t.Context(), sources.Followed{Prefixes: []netip.Prefix{pfx("1.1.1.0/24")}, Networks: []uint32{13335}}, func(u sources.PublicUpdate) {
		got = append(got, fmt.Sprintf("%s %t %v %d %d", u.Prefix, u.Withdrawn, u.Path, u.PeerAS, u.Time.Unix()))
	})
	require.ErrorContains(t, err, "enough")
	assert.Contains(t, <-asked, `"moreSpecific":true`)
	assert.Contains(t, <-asked, `"path":"13335$"`)
	assert.Equal(t, []string{"1.1.1.64/26 true [] 64 1700000000", "1.1.1.0/24 false [64 13335] 64 1700000000", "1.1.1.128/25 false [64 13335] 64 1700000000"}, got)
	require.Error(t, (&sources.RISLive{URL: "ws://127.0.0.1:1"}).Follow(t.Context(), sources.Followed{}, nil))
}

func TestWhatNetworksAnnounce(t *testing.T) {
	s := serve(t, map[string]string{"/data/announced-prefixes/data.json": `{"status":"ok","data":{"prefixes":[
		{"prefix":"1.1.1.0/24","timelines":[{"starttime":"2026-01-01T00:00:00","endtime":"2026-01-02T00:00:00"},{"starttime":"2026-01-05T00:00:00","endtime":"2026-01-06T08:00:00"}]}]}}`})
	x := &sources.RIPEstat{Client: &sources.Client{HTTP: s.Client()}, Base: s.URL}
	got, err := x.LookupNetwork(t.Context(), 13335)
	require.NoError(t, err)
	assert.Equal(t, []sources.Announced{{Prefix: pfx("1.1.1.0/24"), Last: time.Date(2026, 1, 6, 8, 0, 0, 0, time.UTC)}}, got)

	set := sources.NewSet([]sources.Source{x, &sources.RISLive{}}, &policy{set: metastore.LookupPolicy{Enabled: []string{"ripestat", "ris-live"}}}, prometheus.NewRegistry())
	as, err := set.Network(t.Context(), 13335)
	require.NoError(t, err)
	require.Len(t, as, 1)
	assert.Len(t, as[0].Network, 1)
	as, err = set.Network(t.Context(), 64512)
	require.NoError(t, err)
	assert.Equal(t, sources.Refused, as[0].State, "a private number stays inside")
	_, may, err := set.Feed(t.Context(), sources.Followed{Prefixes: []netip.Prefix{pfx("10.0.0.0/8"), pfx("1.1.1.0/24")}, Networks: []uint32{64512, 13335}})
	require.NoError(t, err)
	assert.Equal(t, sources.Followed{Prefixes: []netip.Prefix{pfx("1.1.1.0/24")}, Networks: []uint32{13335}}, may)

	assert.Equal(t, []netip.Prefix{pfx("1.0.0.0/8"), pfx("2.0.0.0/16"), pfx("2600::/32")},
		sources.Outermost([]netip.Prefix{pfx("2600:0:1::/48"), pfx("2.0.0.0/16"), pfx("1.2.0.0/16"), pfx("2600::/32"), pfx("1.0.0.0/8"), pfx("1.2.3.0/24"), pfx("2.0.0.0/16")}))
}
