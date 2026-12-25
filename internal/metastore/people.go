package metastore

import (
	"context"
	"strings"
	"time"
)

// GroupRole is a role that a group has from the configuration of the server,
// besides the access rules.
type GroupRole struct {
	Role   string
	Groups []string
}

// Person is an account with what it may do right now.
type Person struct {
	User
	Access   string `db:"access" json:"access" enum:"none,limited,viewer,operator,admin" doc:"What the account may do now. For people of an identity provider this follows from their groups"`
	RuleID   int64  `db:"rule_id" json:"rule_id,omitempty" doc:"The access rule that gives it, if one does"`
	RuleName string `db:"rule_name" json:"rule_name,omitempty"`
	Sessions int    `db:"sessions" json:"sessions" doc:"Browsers that are signed in"`
}

// PeopleFilter selects accounts. Empty fields do not restrict.
type PeopleFilter struct {
	Text     string // In the name.
	Group    string // Exactly.
	Kind     string // local or sso.
	State    string // active or disabled.
	Access   string
	IdleDays int // Nobody signed in for so long.
	After    string
	Limit    int
}

// effective are the rules that groups can match, from the configuration and
// from the table. Its order is the one in which package api decides. The
// first six arguments of a query belong to it.
const effective = `WITH rules AS (
	SELECT id, name, groups, role, array_position('{limited,viewer,operator,admin}', role) AS rank FROM access_rules WHERE enabled AND NOT guests
	UNION ALL SELECT 0, '', r.groups, r.role, array_position('{limited,viewer,operator,admin}', r.role)
	  FROM (VALUES ($1::text, $2::text[]), ($3, $4), ($5, $6)) AS r (role, groups) WHERE r.role <> ''
) `

func effectiveArgs(env []GroupRole) []any {
	args := make([]any, 0, 16)
	for i := range 3 {
		g := GroupRole{Groups: []string{}}
		if i < len(env) {
			g.Role, g.Groups = env[i].Role, nonNil(env[i].Groups)
		}
		args = append(args, g.Role, g.Groups)
	}
	return args
}

const matching = `LEFT JOIN LATERAL (SELECT r.id, r.name, r.role FROM rules r
	WHERE r.groups && %s OR '*' = ANY(r.groups) ORDER BY r.rank DESC, r.id LIMIT 1) a ON %s `

var peopleFrom = `FROM (SELECT u.*, CASE WHEN u.subject IS NULL THEN u.role ELSE coalesce(a.role, 'none') END AS access,
	  coalesce(a.id, 0) AS rule_id, coalesce(a.name, '') AS rule_name
	FROM users u ` + strings.NewReplacer("%s OR", "u.groups OR", "%s ", "u.subject IS NOT NULL ").Replace(matching) + `) p
	WHERE ($7 = '' OR p.username LIKE $7) AND ($8 = '' OR p.groups @> ARRAY[$8]) AND ($9 = '' OR (p.subject IS NOT NULL) = ($9 = 'sso'))
	  AND ($10 = '' OR p.disabled = ($10 = 'disabled')) AND ($11 = '' OR p.access = $11)
	  AND ($12 = 0 OR coalesce(p.last_login_at, p.created_at) < now() - make_interval(days => $12)) `

// People returns one page of the matching accounts in the order of their
// names, and how many match in all.
func (s *Store) People(ctx context.Context, env []GroupRole, f *PeopleFilter) ([]Person, int, error) {
	text := ""
	if f.Text != "" {
		text = "%" + escapeLike.Replace(strings.ToLower(f.Text)) + "%"
	}
	args := append(effectiveArgs(env), text, f.Group, f.Kind, f.State, f.Access, f.IdleDays)
	var total int
	if err := s.pool.QueryRow(ctx, effective+"SELECT count(*) "+peopleFrom, args...).Scan(&total); err != nil {
		return nil, 0, wrap("count accounts", err)
	}
	ps, err := collect[Person](ctx, s, effective+`SELECT `+userColumns+`, access, rule_id, rule_name,
		(SELECT count(*) FROM sessions s WHERE s.user_id = p.id AND s.expires_at > now()) AS sessions `+peopleFrom+
		"AND p.username > $13 ORDER BY p.username LIMIT $14", append(args, f.After, f.Limit)...)
	return ps, total, err
}

// Group is a group of the identity provider, with what its members may do.
type Group struct {
	Name     string `db:"name" json:"name"`
	People   int    `db:"people" json:"people" doc:"Accounts that had it at their last sign-in"`
	Access   string `db:"access" json:"access" enum:"none,limited,viewer,operator,admin" doc:"What the group alone gives"`
	RuleID   int64  `db:"rule_id" json:"rule_id,omitempty"`
	RuleName string `db:"rule_name" json:"rule_name,omitempty"`
}

var groupsFrom = `FROM (SELECT g.name, g.people, coalesce(a.role, 'none') AS access, coalesce(a.id, 0) AS rule_id, coalesce(a.name, '') AS rule_name
	FROM (SELECT name, sum(n)::int AS people FROM (
	    SELECT unnest(groups) AS name, 1 AS n FROM users WHERE subject IS NOT NULL
	    UNION ALL SELECT unnest(groups), 0 FROM rules) x WHERE name <> '*' GROUP BY name) g ` +
	strings.NewReplacer("%s OR", "ARRAY[g.name] OR", "%s ", "true ").Replace(matching) + `) p
	WHERE ($7 = '' OR lower(p.name) LIKE $7) AND ($8 = '' OR p.access = $8) `

// Groups returns one page of the groups that people had when they signed in, or
// that a rule names, and how many match in all.
func (s *Store) Groups(ctx context.Context, env []GroupRole, text, access, after string, limit int) ([]Group, int, error) {
	if text != "" {
		text = "%" + escapeLike.Replace(strings.ToLower(text)) + "%"
	}
	args := append(effectiveArgs(env), text, access)
	var total int
	if err := s.pool.QueryRow(ctx, effective+"SELECT count(*) "+groupsFrom, args...).Scan(&total); err != nil {
		return nil, 0, wrap("count groups", err)
	}
	gs, err := collect[Group](ctx, s, effective+"SELECT p.* "+groupsFrom+"AND p.name > $9 ORDER BY p.name LIMIT $10", append(args, after, limit)...)
	return gs, total, err
}

// User finds an account by its ID.
func (s *Store) User(ctx context.Context, id int64) (User, error) {
	return one[User](ctx, s, "SELECT "+userColumns+" FROM users WHERE id = $1", id)
}

// SignOut ends every session of an account.
func (s *Store) SignOut(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", id)
	return wrap("end sessions", err)
}

// Forget deletes what is only kept for a while: entries of the audit log, and
// accounts of an identity provider that nobody has used. Such an account comes
// back at the next sign-in, so disabled ones stay, or they would come back
// enabled. So do those with a usable key, because some people only use the API.
func (s *Store) Forget(ctx context.Context, audit, unused time.Duration) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM audit_log WHERE ts < now() - $1::interval", audit); err != nil {
		return wrap("prune audit log", err)
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM users u WHERE subject IS NOT NULL AND NOT disabled AND coalesce(last_login_at, created_at) < now() - $1::interval
		AND NOT EXISTS (SELECT 1 FROM api_keys k WHERE k.user_id = u.id AND k.revoked_at IS NULL AND coalesce(k.expires_at > now(), true))`, unused)
	return wrap("prune accounts", err)
}
