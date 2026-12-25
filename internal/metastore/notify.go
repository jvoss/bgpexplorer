package metastore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// channel carries change notifications between servers. Triggers in the schema
// write to it too.
const channel = "bgpx_live"

// Notify sends a payload of up to 8000 bytes to every listening server.
func (s *Store) Notify(ctx context.Context, payload string) error {
	return s.exec(ctx, "SELECT pg_notify($1, $2)", channel, payload)
}

// Listen calls receive for each notification until the context ends or the
// connection fails. ready runs once notifications can no longer be missed.
func (s *Store) Listen(ctx context.Context, ready func(), receive func(payload string)) error {
	// A connection of its own, because it is busy for as long as it lives.
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig)
	if err != nil {
		return wrap("connect to listen", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		return wrap("listen", err)
	}
	ready()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return wrap("wait for notification", err)
		}
		receive(n.Payload)
	}
}
