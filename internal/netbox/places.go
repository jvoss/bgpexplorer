package netbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// Fields that can give routers their location.
const (
	PlaceSite         = "site"
	PlaceLocation     = "location" // Inside of the site, such as a building or floor.
	PlaceSiteGroup    = "site-group"
	PlaceRegion       = "region"
	PlaceFacility     = "facility" // What the owner of the building calls the site.
	PlaceSiteCustom   = "site-custom"
	PlaceDeviceCustom = "device-custom"
)

const maxLocation = 100

// ErrShrunk stops a sync that would take the location from most routers. A
// token that lost its rights looks just like an empty NetBox.
var ErrShrunk = errors.New("NetBox no longer knows most of the routers, so their locations were kept. Check the token and the ranges, or sync by hand if this is right")

// Places finds where routers are. It fills in the device and location of each,
// or leaves both empty for those that NetBox does not know.
func (c *Client) Places(ctx context.Context, n *metastore.NetBox, routers []metastore.RouterPlace) ([]metastore.RouterPlace, error) {
	conn, err := c.dial(n)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(routers)
	var addrs []netip.Addr
	byAddr := map[netip.Addr][]int{}
	for i := range out {
		out[i].Device, out[i].Location = "", ""
		for _, t := range append([]string{out[i].Router}, out[i].Addresses...) {
			if a, err := netip.ParseAddr(t); err == nil && conn.covers(netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())) {
				a = a.Unmap()
				if byAddr[a] == nil {
					addrs = append(addrs, a)
				}
				byAddr[a] = append(byAddr[a], i)
			}
		}
	}
	type owner struct {
		kind string
		id   int64
	}
	owners := map[int]owner{}
	ids := map[string][]int64{}
	for part := range slices.Chunk(addrs, perAsk) {
		q := url.Values{"limit": {"1000"}}
		for _, a := range part {
			q.Add("address", a.String())
		}
		var got page[addressRow]
		if err := c.ask(ctx, conn, "/api/ipam/ip-addresses/", q, &got); err != nil {
			return nil, err
		}
		// Sessions run in the global table, so an entry without a VRF comes first.
		slices.SortStableFunc(got.Results, func(a, b addressRow) int { return cmp.Compare(len(a.VRF.text()), len(b.VRF.text())) })
		for i := range got.Results {
			r := &got.Results[i]
			p, err := netip.ParsePrefix(r.Address)
			if err != nil || r.Object == nil {
				continue
			}
			o, name := owner{"/api/dcim/devices/", 0}, r.Object.Device
			if name == nil {
				o.kind, name = "/api/virtualization/virtual-machines/", r.Object.Machine
			}
			if name == nil {
				continue
			}
			o.id = name.ID
			for _, k := range byAddr[p.Addr().Unmap()] {
				if _, known := owners[k]; !known {
					owners[k], out[k].Device = o, name.text()
					ids[o.kind] = append(ids[o.kind], o.id)
				}
			}
		}
	}
	type standing struct {
		ID       int64          `json:"id"`
		Site     *named         `json:"site"`
		Location *named         `json:"location"`
		Custom   map[string]any `json:"custom_fields"`
	}
	places, sites, siteIDs := map[owner]string{}, map[owner]int64{}, []int64{}
	for kind, list := range ids {
		found, err := byID[standing](ctx, c, conn, kind, list)
		if err != nil {
			return nil, err
		}
		for _, d := range found {
			o := owner{kind, d.ID}
			switch n.Places {
			case PlaceSite:
				places[o] = d.Site.text()
			case PlaceLocation:
				places[o] = d.Location.text()
			case PlaceDeviceCustom:
				places[o] = customText(d.Custom[n.PlacesField])
			default:
				if d.Site != nil {
					sites[o] = d.Site.ID
					siteIDs = append(siteIDs, d.Site.ID)
				}
			}
		}
	}
	names, err := c.siteNames(ctx, conn, n, siteIDs)
	if err != nil {
		return nil, err
	}
	for i, o := range owners {
		out[i].Location = clip(cmp.Or(places[o], names[sites[o]]))
	}
	return out, nil
}

// siteNames returns the chosen field of sites.
func (c *Client) siteNames(ctx context.Context, conn *conn, n *metastore.NetBox, ids []int64) (map[int64]string, error) {
	names := map[int64]string{}
	type site struct {
		ID       int64          `json:"id"`
		Region   *named         `json:"region"`
		Group    *named         `json:"group"`
		Facility string         `json:"facility"`
		Custom   map[string]any `json:"custom_fields"`
	}
	found, err := byID[site](ctx, c, conn, "/api/dcim/sites/", ids)
	if err != nil {
		return nil, err
	}
	for _, s := range found {
		switch n.Places {
		case PlaceRegion:
			names[s.ID] = s.Region.text()
		case PlaceSiteGroup:
			names[s.ID] = s.Group.text()
		case PlaceFacility:
			names[s.ID] = s.Facility
		default:
			names[s.ID] = customText(s.Custom[n.PlacesField])
		}
	}
	return names, nil
}

func byID[T any](ctx context.Context, c *Client, conn *conn, path string, ids []int64) ([]T, error) {
	slices.Sort(ids)
	var out []T
	for part := range slices.Chunk(slices.Compact(ids), perAsk) {
		q := url.Values{"limit": {"1000"}}
		for _, id := range part {
			q.Add("id", strconv.FormatInt(id, 10))
		}
		var got page[T]
		if err := c.ask(ctx, conn, path, q, &got); err != nil {
			return nil, err
		}
		out = append(out, got.Results...)
	}
	return out, nil
}

// customText reads a custom field, which can be text, a number, or an object
// that has a name.
func customText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case map[string]any:
		for _, k := range []string{"name", "label", "display"} {
			if s, ok := v[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxLocation {
		return string(r[:maxLocation])
	}
	return s
}

// Sync gives routers without a location the one from NetBox. New routers are
// looked up at once, the others as often as the setting says. With all, somebody
// asked for it: every router is looked up, whatever comes out.
func (c *Client) Sync(ctx context.Context, meta *metastore.Store, now time.Time, all bool) error {
	n, err := meta.NetBox(ctx)
	if err != nil || !n.Enabled || n.Places == "" {
		return err
	}
	before := now.Add(-time.Duration(n.PlacesEvery) * time.Minute)
	if all {
		before = now.Add(time.Hour)
	}
	due, err := meta.RouterPlaces(ctx, before)
	if err != nil || len(due) == 0 {
		return err
	}
	found, err := c.Places(ctx, &n, due)
	if err == nil && !all {
		had, lost := 0, 0
		for i := range due {
			if due[i].Location != "" {
				if had++; found[i].Device == "" {
					lost++
				}
			}
		}
		if had >= 10 && lost > had/2 {
			err = ErrShrunk
		}
	}
	if err != nil {
		return errors.Join(fmt.Errorf("find routers in NetBox: %w", err), meta.PlacesFailed(ctx, err.Error()))
	}
	return meta.SavePlaces(ctx, found)
}
