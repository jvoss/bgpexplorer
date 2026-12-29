-- A table outlives its session: the routes of a session that ended stay for a
-- while, and the next session may go on with them.
ALTER TABLE peers
    -- The session that began the table. It counts only together with the session
    -- that it was recorded for: an older server changes session_id and knows
    -- nothing of these.
    ADD COLUMN table_id      bigint,
    ADD COLUMN table_session bigint,
    -- Since when the routes of a session that ended are kept.
    ADD COLUMN held_since    timestamptz,
    -- When the server withdrew the routes of a session that ended.
    ADD COLUMN withdrawn_at  timestamptz,
    -- Whether the next session has to start a new table.
    ADD COLUMN renew         boolean NOT NULL DEFAULT false,
    -- The session during which the routes of its table were last counted.
    ADD COLUMN checked_session bigint;
CREATE INDEX peers_renew ON peers (collector) WHERE renew;
CREATE INDEX peers_held ON peers (collector, id) WHERE held_since IS NOT NULL;

DROP VIEW peer_views;
CREATE VIEW peer_views AS
SELECT p.*, coalesce(s.collector, p.collector) AS speaker, count(*) FILTER (WHERE live) OVER (PARTITION BY p.view) AS live_copies,
       CASE WHEN p.table_session = p.session_id THEN p.table_id ELSE p.session_id END AS current_table,
       CASE WHEN p.table_session = p.session_id AND NOT p.up THEN p.held_since END AS kept_since
FROM (SELECT p.*, p.up AND c.connected AND c.last_seen > now() - interval '90 seconds' AS live
      FROM peers p JOIN collectors c ON c.id = p.collector) p
LEFT JOIN LATERAL (SELECT collector FROM speakers s WHERE s.view = p.view ORDER BY since DESC LIMIT 1) s ON true;

-- Routes of a kept table that the router did not announce again, by their
-- fingerprint, until they are withdrawn.
CREATE TABLE missing_routes (
    id        bigserial PRIMARY KEY,
    collector text NOT NULL,
    peer_id   text NOT NULL,
    seq       bigint NOT NULL,
    keys      bigint[] NOT NULL,
    size      integer GENERATED ALWAYS AS (cardinality(keys)) STORED,
    UNIQUE (collector, peer_id, seq)
);
