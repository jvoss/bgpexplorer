package metastore

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RouterName is a name that people give to a router, by the address it connects
// from. An empty one takes it back.
type RouterName struct {
	Router string `db:"router" json:"address" maxLength:"60" doc:"Where the router connects from"`
	Name   string `db:"name" json:"name" maxLength:"100" doc:"Empty for what the router calls itself"`
}

// named is SQL for the name of a router. What people gave it comes first.
func named(router, reported string) string {
	return "coalesce((SELECT nullif(rn.name, '') FROM router_names rn WHERE rn.router = " + router + "), " + reported + ")"
}

func rename(ctx context.Context, tx pgx.Tx, routers []string) error {
	at := named("peers.router", "peers.reported_name")
	_, err := tx.Exec(ctx, "UPDATE peers SET router_name = "+at+" WHERE router = ANY($1) AND router_name != "+at, routers)
	return wrap("name routers", err)
}

// NameRouters gives names to routers, or takes them back. Their sessions have
// them at once. Rename brings them to the routes.
func (s *Store) NameRouters(ctx context.Context, ns []RouterName) error {
	routers, names := make([]string, len(ns)), make([]string, len(ns))
	for i, n := range ns {
		routers[i], names[i] = n.Router, n.Name
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO router_names (router, name) SELECT * FROM unnest($1::text[], $2::text[])
			ON CONFLICT (router) DO UPDATE SET name = excluded.name, pending = true, updated_at = now()`, routers, names); err != nil {
			return wrap("save names", err)
		}
		before, err := knownAs(ctx, tx)
		if err != nil {
			return err
		}
		if err := rename(ctx, tx, routers); err != nil {
			return err
		}
		after, err := knownAs(ctx, tx)
		if err != nil {
			return err
		}
		return followNames(ctx, tx, renamed(before, after))
	})
}

type knownName struct {
	Router string `db:"router"`
	Name   string `db:"router_name"`
}

// knownAs tells the name of every router, by its address.
func knownAs(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	rows, err := tx.Query(ctx, "SELECT DISTINCT ON (router) router, router_name FROM peers ORDER BY router, since DESC")
	if err != nil {
		return nil, wrap("read names", err)
	}
	ks, err := pgx.CollectRows(rows, pgx.RowToStructByName[knownName])
	names := make(map[string]string, len(ks))
	for _, k := range ks {
		names[k.Router] = k.Name
	}
	return names, wrap("read names", err)
}

// renamed lists by old name what its routers are called now. The old one is
// among them while some router keeps it.
func renamed(before, after map[string]string) map[string][]string {
	now := map[string][]string{}
	for router, old := range before {
		if after[router] != old {
			now[old] = nil
		}
	}
	for router, old := range before {
		if _, ok := now[old]; ok && !slices.Contains(now[old], after[router]) {
			now[old] = append(now[old], after[router])
		}
	}
	for old, names := range now {
		// The one that people wrote stays in front.
		slices.SortFunc(names, func(a, b string) int {
			if (a == old) != (b == old) {
				if a == old {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
	}
	return now
}

// followNames puts new names into what people saved with the old ones, or
// alerts would stay away without a word.
func followNames(ctx context.Context, tx pgx.Tx, now map[string][]string) error {
	if len(now) == 0 {
		return nil
	}
	if err := followIn(ctx, tx, "alert_rules", "selector", func(s *Selector) {
		s.Routers, s.Query = namesNow(s.Routers, now), queryNow(s.Query, now)
	}); err != nil {
		return err
	}
	if err := followIn(ctx, tx, "monitors", "config", func(c *MonitorConfig) {
		c.Query, c.Must = queryNow(c.Query, now), queryNow(c.Must, now)
	}); err != nil {
		return err
	}
	// Here an address means the router as well, whatever it is called.
	named := maps.Clone(now)
	maps.DeleteFunc(named, func(old string, _ []string) bool { _, err := netip.ParseAddr(old); return err == nil })
	return followIn(ctx, tx, "maintenance", "routers", func(rs *[]string) { *rs = namesNow(*rs, named) })
}

// followIn changes one column of every row where that makes a difference. The
// names of table and column come from the code only.
func followIn[T any](ctx context.Context, tx pgx.Tx, table, column string, change func(*T)) error {
	type saved struct {
		ID    int64
		Value T
	}
	rows, err := tx.Query(ctx, "SELECT id, "+column+" FROM "+table+" ORDER BY id FOR UPDATE")
	if err != nil {
		return wrap("follow names", err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[saved])
	if err != nil {
		return wrap("follow names", err)
	}
	for i := range all {
		was := fmt.Sprintf("%#v", all[i].Value)
		change(&all[i].Value)
		if fmt.Sprintf("%#v", all[i].Value) == was {
			continue
		}
		if _, err := tx.Exec(ctx, "UPDATE "+table+" SET "+column+" = $1 WHERE id = $2", all[i].Value, all[i].ID); err != nil {
			return wrap("follow names", err)
		}
	}
	return nil
}

func namesNow(list []string, now map[string][]string) []string {
	var out []string
	for _, old := range list {
		names, ok := now[old]
		if !ok {
			names = []string{old}
		}
		for _, n := range names {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	if out == nil {
		return list
	}
	return out
}

// routerTerm finds the routers in a search, between spaces and with or without
// quotation marks. Text in the quotation marks of other terms is skipped.
var routerTerm = regexp.MustCompile(`(?i)(^|\s)(router:)("[^"]*"|[^\s"]+)|"[^"]*"`)

// queryNow changes the routers in a search. It can name one only, so where an
// old name has become several it stays.
func queryNow(query string, now map[string][]string) string {
	return routerTerm.ReplaceAllStringFunc(query, func(term string) string {
		m := routerTerm.FindStringSubmatch(term)
		names := now[strings.Trim(m[3], `"`)]
		if m[2] == "" || len(names) != 1 {
			return term
		}
		name := names[0]
		if strings.ContainsAny(name, " \t") || strings.HasPrefix(m[3], `"`) {
			name = `"` + name + `"`
		}
		return m[1] + m[2] + name
	})
}

// GivenNames returns the names that people gave, by address.
func (s *Store) GivenNames(ctx context.Context) (map[string]string, error) {
	ns, err := collect[RouterName](ctx, s, "SELECT router, name FROM router_names WHERE name != ''")
	names := make(map[string]string, len(ns))
	for _, n := range ns {
		names[n.Router] = n.Name
	}
	return names, err
}

// SourceName is what routes from one address and source have to say.
type SourceName struct {
	Router string `db:"router"`
	Source string `db:"source"`
	Name   string `db:"router_name"`
}

// Renamed lists the names that stored routes may lack.
func (s *Store) Renamed(ctx context.Context) ([]SourceName, error) {
	return collect[SourceName](ctx, s, `SELECT DISTINCT ON (router, source) router, source, router_name FROM peers
		WHERE router IN (SELECT router FROM router_names WHERE pending) ORDER BY router, source, since DESC`)
}

// RenameDone notes that routes have the names given before a time.
func (s *Store) RenameDone(ctx context.Context, before time.Time) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// A session that started in the same moment may have missed its name.
		rows, err := tx.Query(ctx, "UPDATE router_names SET pending = false WHERE pending AND updated_at < $1 RETURNING router", before)
		if err != nil {
			return wrap("finish names", err)
		}
		routers, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(routers) == 0 {
			return wrap("finish names", err)
		}
		if err := rename(ctx, tx, routers); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM router_names WHERE name = '' AND NOT pending")
		return wrap("forget names", err)
	})
}
