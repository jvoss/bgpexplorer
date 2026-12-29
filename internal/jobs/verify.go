package jobs

import (
	"context"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// maxChecks is how many tables are counted in one statement.
const maxChecks = 1000

// VerifyTables counts the routes of tables that went on after a short break,
// once for each time, and compares that with what their collectors count. What
// was not sent again must be here already. If it is not, nobody would notice
// before the route changes. So the next session of such a peer starts a new
// table.
func (r *Runner) VerifyTables(ctx context.Context, _ time.Time) error {
	ps, err := r.Meta.Unchecked(ctx, maxChecks)
	if err != nil || len(ps) == 0 {
		return err
	}
	views, of := make([]routestore.View, len(ps)), map[routestore.View]*metastore.Peer{}
	for i := range ps {
		views[i] = routestore.View{Collector: ps[i].Collector, PeerID: ps[i].ID}
		of[views[i]] = &ps[i]
	}
	cs, err := r.Routes.CountTables(routestore.Background(ctx), views)
	if err != nil {
		return err
	}
	for i := range cs {
		c := &cs[i]
		p := of[c.View]
		// Those that changed since the collector counted may have been there or not.
		wrong := c.Told < c.Same || c.Told > c.Same+c.Changed
		if wrong {
			r.Log.Warn("a table differs from what its collector has, the next session sends all of it again",
				"collector", p.Collector, "router", p.RouterName, "peer", p.ID, "collector_has", c.Told, "stored", c.Same, "changed_since", c.Changed)
			if r.Stats != nil {
				r.Stats.mismatches.Inc()
			}
		}
		if err := r.Meta.TableChecked(ctx, p, wrong); err != nil {
			return err
		}
	}
	return nil
}
