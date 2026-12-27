CREATE TABLE users (
    id            bigserial PRIMARY KEY,
    username      text NOT NULL UNIQUE CHECK (username = lower(username)),
    password_hash text NOT NULL, -- Empty for people of an identity provider.
    subject       text UNIQUE,   -- Who they are to the provider.
    groups        text[] NOT NULL DEFAULT '{}', -- What the provider said at the last sign-in.
    role          text NOT NULL CHECK (role IN ('limited', 'viewer', 'operator', 'admin')),
    disabled      boolean NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
);
CREATE INDEX users_groups ON users USING gin (groups);

-- Only hashes of tokens are stored, so a copy of this table opens nothing.
CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen  timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id);
CREATE INDEX sessions_expiry ON sessions (expires_at);

CREATE TABLE api_keys (
    id           bigserial PRIMARY KEY,
    name         text NOT NULL,
    hint         text NOT NULL,
    key_hash     bytea NOT NULL UNIQUE,
    role         text NOT NULL CHECK (role IN ('viewer', 'operator')), -- For a personal key, the most it can do.
    user_id      bigint REFERENCES users ON DELETE CASCADE, -- Whose key it is. Empty for shared keys.
    created_by   text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz, -- Empty means never.
    last_used_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX api_keys_user ON api_keys (user_id);

CREATE TABLE vrfs (
    id          bigserial PRIMARY KEY,
    name        text NOT NULL UNIQUE,
    description text NOT NULL DEFAULT '',
    customer    text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX vrfs_name ON vrfs (lower(name));

CREATE TABLE vrf_targets (
    vrf_id    bigint NOT NULL REFERENCES vrfs ON DELETE CASCADE,
    rt        text NOT NULL,
    direction text NOT NULL CHECK (direction IN ('import', 'export')),
    PRIMARY KEY (vrf_id, direction, rt)
);
CREATE INDEX vrf_targets_rt ON vrf_targets (rt);

CREATE TABLE collectors (
    id           text PRIMARY KEY,
    location     text NOT NULL DEFAULT '',
    version      text NOT NULL DEFAULT '',
    remote_addr  text NOT NULL DEFAULT '',
    boot_id      bigint NOT NULL,
    connected_at timestamptz NOT NULL DEFAULT now(),
    last_seen    timestamptz NOT NULL DEFAULT now(),
    connected    boolean NOT NULL DEFAULT true,
    -- Revisions of the managed configuration: last sent, and last put to use.
    config_sent    text NOT NULL DEFAULT '',
    config_applied text NOT NULL DEFAULT '',
    config_problem text NOT NULL DEFAULT '',
    -- The connection that is in use. One that is dead may be noticed late.
    stream       text NOT NULL DEFAULT '',
    -- When it last sent changes that had waited for long.
    behind_at    timestamptz NOT NULL DEFAULT 'epoch',
    -- Why the server refuses it.
    refused      text NOT NULL DEFAULT '',
    -- What an administrator set here for a collector that joined with a key of
    -- its own. One with a certificate has a file for this.
    joined       boolean NOT NULL DEFAULT false,
    -- Whether it does what a file of its own says instead.
    own_settings boolean NOT NULL DEFAULT false,
    -- Whether one with a certificate ever had this name. That certificate may
    -- still exist, so the name must not be forgotten.
    certified    boolean NOT NULL DEFAULT false,
    asn          bigint NOT NULL DEFAULT 0,  -- 0 speaks no BGP.
    router_id    text NOT NULL DEFAULT '',
    listen       text[] NOT NULL DEFAULT '{}', -- Empty means every address.
    bgp_port     int NOT NULL DEFAULT 179,
    bmp_port     int NOT NULL DEFAULT 0,     -- 0 takes no BMP.
    max_prefixes int NOT NULL DEFAULT 0,     -- 0 means the default.
    settings_at  timestamptz NOT NULL DEFAULT now(),
    -- Set while its access is withdrawn, whatever it identifies itself with.
    revoked_at   timestamptz
);

-- Collectors identify themselves with a key that they made. One that nobody
-- accepted yet can do nothing but wait.
CREATE TABLE collector_keys (
    fingerprint text PRIMARY KEY,
    state       text NOT NULL CHECK (state IN ('waiting', 'refused', 'accepted')),
    collector   text UNIQUE REFERENCES collectors ON DELETE CASCADE,
    name        text NOT NULL, -- What it asks to be called.
    location    text NOT NULL,
    version     text NOT NULL,
    remote_addr text NOT NULL,
    network     text NOT NULL, -- That it asks from, to limit how many do.
    first_seen  timestamptz NOT NULL DEFAULT now(),
    last_seen   timestamptz NOT NULL DEFAULT now(),
    CHECK ((state = 'accepted') = (collector IS NOT NULL))
);

-- Names whose pass does not count any more, because the
-- collector was cut off or removed once.
-- Whoever got hold of it must not come back after the collector was removed,
-- replaced or restored.
CREATE TABLE collector_passes_revoked (
    collector text PRIMARY KEY -- Which may not exist any more.
);

-- How collectors may ask to join, and what the server proves itself with.
CREATE TABLE collector_joining (
    one     boolean PRIMARY KEY DEFAULT true CHECK (one),
    enabled boolean NOT NULL DEFAULT true,
    ranges  text[] NOT NULL DEFAULT '{}', -- Empty means from anywhere.
    key     bytea,                        -- Encrypted.
    fingerprint text NOT NULL DEFAULT ''
);
INSERT INTO collector_joining DEFAULT VALUES;

-- Routers that collectors accept. An address may be a range, whose routers
-- then need no entry of their own.
CREATE TABLE neighbors (
    id           bigserial PRIMARY KEY,
    protocol     text NOT NULL CHECK (protocol IN ('bgp', 'bmp')),
    name         text NOT NULL,
    description  text NOT NULL,
    address      text NOT NULL,
    location     text NOT NULL,
    collectors   text[] NOT NULL, -- Empty means all of them.
    enabled      boolean NOT NULL,
    asn          bigint NOT NULL,
    local_asn    bigint NOT NULL,
    password     bytea, -- Encrypted.
    families     text[] NOT NULL,
    addresses    text[] NOT NULL,
    add_path     boolean NOT NULL,
    hold_time    int NOT NULL,
    connect      boolean NOT NULL,
    port         int NOT NULL,
    ttl_security int NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX neighbors_address ON neighbors (address);

-- Where routers stand, by the address they connect from.
CREATE TABLE locations (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL UNIQUE,
    ranges     text[] NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- What the operator calls an AS, or a range of them. The narrowest one applies.
CREATE TABLE as_names (
    id          bigserial PRIMARY KEY,
    first       bigint NOT NULL,
    last        bigint NOT NULL,
    name        text NOT NULL,
    description text NOT NULL,
    ours        boolean NOT NULL DEFAULT false, -- One of the operator's own networks.
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (first <= last),
    UNIQUE (first, last)
);

-- The public list, replaced as a whole.
CREATE TABLE public_as_names (
    asn  bigint PRIMARY KEY,
    name text NOT NULL
);
CREATE TABLE public_as_names_load (
    one       boolean PRIMARY KEY DEFAULT true CHECK (one),
    loaded_at timestamptz NOT NULL
);

-- What communities mean. Those of the operator go before the public list, which
-- is replaced as a whole.
CREATE TABLE communities (
    id         bigserial PRIMARY KEY,
    pattern    text NOT NULL UNIQUE,
    text       text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE public_communities (
    pattern text NOT NULL,
    text    text NOT NULL
);
CREATE TABLE public_communities_load (
    one       boolean PRIMARY KEY DEFAULT true CHECK (one),
    loaded_at timestamptz NOT NULL
);

CREATE TABLE peers (
    collector   text NOT NULL REFERENCES collectors ON DELETE CASCADE,
    id          text NOT NULL,
    source      text NOT NULL,
    router      text NOT NULL,
    router_name text NOT NULL,
    -- What the router or its entry says. router_names goes before it.
    reported_name text NOT NULL,
    address     text NOT NULL,
    asn         bigint NOT NULL,
    local_asn   bigint NOT NULL,
    bgp_id      text NOT NULL,
    vrf_rd      text NOT NULL,
    -- What the router calls the VRF. Only its Loc-RIB has to say so.
    vrf_name    text NOT NULL DEFAULT '',
    -- What the router's configuration says about the neighbor, and what the
    -- router says it runs. Only BMP tells.
    description text NOT NULL DEFAULT '',
    software    text NOT NULL DEFAULT '',
    rib         text NOT NULL,
    families    text[] NOT NULL,
    addresses   text[] NOT NULL DEFAULT '{}',
    location    text NOT NULL DEFAULT '',
    -- What the peer's entry or a location's ranges say. Where that is empty, the
    -- location comes from router_places.
    given_location text NOT NULL DEFAULT '',
    -- What is watched, whichever collector does it.
    view        text NOT NULL,
    up          boolean NOT NULL,
    since       timestamptz NOT NULL,
    session_id  bigint NOT NULL,
    flaps       bigint NOT NULL DEFAULT 0,
    down_reason text NOT NULL DEFAULT '',
    -- False from session start until routes of earlier sessions are gone.
    synced      boolean NOT NULL DEFAULT false,
    -- Whether the live table may hold routes of earlier sessions.
    leftover    boolean NOT NULL DEFAULT true,
    -- When its table was complete for the first time. What arrived until then is
    -- not a change.
    first_table_at timestamptz,
    PRIMARY KEY (collector, id)
);
CREATE INDEX peers_unsynced ON peers (since) WHERE NOT synced;

CREATE INDEX peers_view ON peers (view);
CREATE INDEX peers_router ON peers (router_name);
CREATE INDEX peers_vrf ON peers (router_name, vrf_rd) WHERE vrf_rd != '';
-- Who has an address: one for each way to have it.
CREATE INDEX peers_router_address ON peers (router);
CREATE INDEX peers_address ON peers (address);
CREATE INDEX peers_bgp_id ON peers (bgp_id);
CREATE INDEX peers_addresses ON peers USING gin (addresses);

-- Collectors whose routes all have to go, because their access was withdrawn or
-- they were removed.
CREATE TABLE collector_purges (
    collector text PRIMARY KEY, -- Which may not exist any more.
    covered   text[] NOT NULL,  -- Peers that another collector sees as well.
    stream    text NOT NULL,    -- The connection that has to end first.
    asked     timestamptz NOT NULL DEFAULT clock_timestamp(),
    passes    int NOT NULL DEFAULT 0,
    running   boolean NOT NULL DEFAULT false
);

-- Routes to withdraw: those of a peer that it announced in a session before
-- one, as of a time in nanoseconds. A job does many at once, because each pass
-- reads the whole live table.
CREATE TABLE sweeps (
    collector text NOT NULL,
    peer_id   text NOT NULL,
    family    text NOT NULL,
    before    bigint NOT NULL,
    seq       bigint NOT NULL,
    PRIMARY KEY (collector, peer_id, family, before, seq)
);

-- Routers may peer with several collectors for redundancy, which then see the
-- same view. The live table holds every copy, but history is written from one,
-- the speaker, so that redundancy does not multiply storage. A row says who
-- spoke from when on. recorded turns true once a new speaker's table has been
-- copied into history.
CREATE TABLE speakers (
    view      text NOT NULL,
    since     timestamptz NOT NULL,
    collector text NOT NULL,
    peer_id   text NOT NULL,
    recorded  boolean NOT NULL,
    PRIMARY KEY (view, since)
);
CREATE INDEX speakers_unrecorded ON speakers (since) WHERE NOT recorded;

CREATE VIEW peer_views AS
SELECT p.*, coalesce(s.collector, p.collector) AS speaker, count(*) FILTER (WHERE live) OVER (PARTITION BY p.view) AS live_copies
FROM (SELECT p.*, p.up AND c.connected AND c.last_seen > now() - interval '90 seconds' AS live
      FROM peers p JOIN collectors c ON c.id = p.collector) p
LEFT JOIN LATERAL (SELECT collector FROM speakers s WHERE s.view = p.view ORDER BY since DESC LIMIT 1) s ON true;

CREATE TABLE peer_events (
    id        bigserial PRIMARY KEY,
    ts        timestamptz NOT NULL,
    collector text NOT NULL,
    peer_id   text NOT NULL,
    up        boolean NOT NULL,
    reason    text NOT NULL DEFAULT '',
    stored_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (collector, peer_id, ts, up)
);
CREATE INDEX peer_events_recent ON peer_events (ts DESC, id DESC);

CREATE TABLE anomalies (
    id          bigserial PRIMARY KEY,
    fingerprint text NOT NULL,
    kind        text NOT NULL,
    severity    text NOT NULL CHECK (severity IN ('critical', 'warning', 'info')),
    title       text NOT NULL,
    family      text NOT NULL DEFAULT '',
    nlri        text NOT NULL DEFAULT '',
    rd          text NOT NULL DEFAULT '',
    collector   text NOT NULL DEFAULT '',
    peer_id     text NOT NULL DEFAULT '',
    details     jsonb NOT NULL DEFAULT '{}',
    status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'acknowledged', 'resolved')),
    first_seen  timestamptz NOT NULL,
    last_seen   timestamptz NOT NULL,
    occurrences bigint NOT NULL DEFAULT 1,
    updated_by  text NOT NULL DEFAULT '',
    note        text NOT NULL DEFAULT ''
);
-- One live record per problem; a recurrence after resolution is a new one.
CREATE UNIQUE INDEX anomalies_live ON anomalies (fingerprint) WHERE status != 'resolved';
CREATE INDEX anomalies_recent ON anomalies (last_seen DESC, id DESC);

-- What the detectors look for. A kind without a row is on.
CREATE TABLE anomaly_kinds (
    kind       text PRIMARY KEY,
    enabled    boolean NOT NULL,
    scope      text NOT NULL DEFAULT '' CHECK (scope IN ('', 'all', 'mine')), -- Empty means what anomaly_scope says.
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- Many networks use several exits for each location on purpose.
INSERT INTO anomaly_kinds (kind, enabled, updated_by) VALUES ('location-outlier', false, '');

-- Whose routes the detectors look at. Without a row, everybody's.
CREATE TABLE anomaly_scope (
    one        boolean PRIMARY KEY DEFAULT true CHECK (one),
    scope      text NOT NULL CHECK (scope IN ('all', 'mine')),
    prefixes   cidr[] NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Conditions that people define. What they find becomes anomalies.
CREATE TABLE monitors (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL UNIQUE,
    enabled    boolean NOT NULL,
    kind       text NOT NULL CHECK (kind IN ('threshold', 'change', 'expect', 'public')),
    severity   text NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    config     jsonb NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- Apart, because it changes every minute and nobody needs to hear about it.
CREATE TABLE monitor_runs (
    id         bigint PRIMARY KEY REFERENCES monitors ON DELETE CASCADE,
    last_run   timestamptz,
    last_error text NOT NULL DEFAULT ''
);

-- The prefixes that monitors know of the networks they follow. A row without any
-- says that a network announced nothing when its monitor started.
CREATE TABLE monitor_networks (
    id       bigint NOT NULL REFERENCES monitors ON DELETE CASCADE,
    asn      bigint NOT NULL,
    -- Since when, by prefix. The year 1 for what was there at the start.
    prefixes jsonb NOT NULL,
    PRIMARY KEY (id, asn)
);

-- What may be asked of sources outside. Without a row, nothing.
CREATE TABLE lookup_policy (
    one           boolean PRIMARY KEY DEFAULT true CHECK (one),
    allow_private boolean NOT NULL DEFAULT false,
    ranges        cidr[] NOT NULL DEFAULT '{}',
    enabled       text[] NOT NULL DEFAULT '{}',
    updated_by    text NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- The NetBox server of the operator. Without a row, none.
CREATE TABLE netbox (
    one        boolean PRIMARY KEY DEFAULT true CHECK (one),
    enabled    boolean NOT NULL,
    url        text NOT NULL,
    token      bytea NOT NULL, -- Encrypted.
    ca         text NOT NULL DEFAULT '',
    ranges     cidr[] NOT NULL DEFAULT '{}',
    -- Which field gives routers their location. Empty means none. The custom ones
    -- need the name of the field.
    places       text NOT NULL DEFAULT '' CHECK (places IN ('', 'site', 'location', 'site-group', 'region', 'facility', 'site-custom', 'device-custom')),
    places_field text NOT NULL DEFAULT '',
    places_every integer NOT NULL DEFAULT 60 CHECK (places_every BETWEEN 5 AND 10080), -- Minutes.
    places_error text NOT NULL DEFAULT '',
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- The colors of the site, for light and dark. No row means the default.
CREATE TABLE theme (
    one        boolean PRIMARY KEY DEFAULT true CHECK (one),
    colors     jsonb NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- What people here call a router, by the address it connects from. An empty name
-- was taken back. Pending until the routes stored before carry the name too.
CREATE TABLE router_names (
    router     text PRIMARY KEY,
    name       text NOT NULL,
    pending    boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Where NetBox says that routers are. An empty location was looked up in vain.
CREATE TABLE router_places (
    router    text PRIMARY KEY,
    device    text NOT NULL,
    location  text NOT NULL,
    synced_at timestamptz NOT NULL DEFAULT now()
);

-- What guests and the groups of an identity provider may do. The rule with the
-- highest role wins; among limited ones, the first.
CREATE TABLE access_rules (
    id              bigserial PRIMARY KEY,
    name            text NOT NULL UNIQUE,
    enabled         boolean NOT NULL,
    guests          boolean NOT NULL,
    groups          text[] NOT NULL DEFAULT '{}',
    role            text NOT NULL CHECK (role IN ('limited', 'viewer', 'operator', 'admin')),
    global_table    boolean NOT NULL DEFAULT false,
    private_ranges  boolean NOT NULL DEFAULT false,
    ranges          cidr[] NOT NULL DEFAULT '{}',
    vrfs            bigint[] NOT NULL DEFAULT '{}',
    search          boolean NOT NULL DEFAULT false,
    history         boolean NOT NULL DEFAULT false,
    communities     boolean NOT NULL DEFAULT false,
    updated_by      text NOT NULL,
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CHECK (NOT guests OR role = 'limited')
);
CREATE UNIQUE INDEX access_rules_guests ON access_rules (guests) WHERE guests;
-- VRFs that routers report over BMP and that guests may see, by name in lower
-- case. Without a rule for guests they see nothing.
CREATE TABLE public_vrfs (
    name       text PRIMARY KEY,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Every status change of an anomaly, for alert rules to follow.
CREATE TABLE anomaly_events (
    id         bigserial PRIMARY KEY,
    anomaly_id bigint NOT NULL REFERENCES anomalies ON DELETE CASCADE,
    status     text NOT NULL,
    stored_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX anomaly_events_anomaly ON anomaly_events (anomaly_id);
CREATE FUNCTION record_anomaly_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO anomaly_events (anomaly_id, status) VALUES (NEW.id, NEW.status);
    RETURN NULL;
END $$;
CREATE TRIGGER anomaly_opened AFTER INSERT ON anomalies FOR EACH ROW EXECUTE FUNCTION record_anomaly_event();
CREATE TRIGGER anomaly_changed AFTER UPDATE OF status, severity ON anomalies FOR EACH ROW
    WHEN (OLD.status IS DISTINCT FROM NEW.status OR OLD.severity IS DISTINCT FROM NEW.severity) EXECUTE FUNCTION record_anomaly_event();

CREATE TABLE alert_destinations (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL UNIQUE,
    kind       text NOT NULL CHECK (kind IN ('webhook', 'kafka')),
    summary    text NOT NULL, -- Host or topic, safe to show.
    config     bytea NOT NULL, -- Encrypted; webhook URLs often contain a token.
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE alert_rules (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL UNIQUE,
    enabled        boolean NOT NULL,
    source         text NOT NULL CHECK (source IN ('anomaly', 'session', 'route')),
    selector       jsonb NOT NULL,
    destination_id bigint REFERENCES alert_destinations,
    created_by     text NOT NULL,
    -- Position in the source. It only moves after a successful delivery.
    cursor_at      timestamptz NOT NULL DEFAULT now(),
    cursor_id      numeric(20) NOT NULL DEFAULT 0,
    cursor_key     numeric(20) NOT NULL DEFAULT 0,
    delivered      bigint NOT NULL DEFAULT 0,
    last_delivery  timestamptz,
    failures       integer NOT NULL DEFAULT 0,
    next_attempt   timestamptz NOT NULL DEFAULT now(),
    last_error     text NOT NULL DEFAULT ''
);

-- Planned work. Alerts about the routers and locations wait until it is over,
-- and are sent then if the problem is still there. Without either, all wait.
CREATE TABLE maintenance (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL,
    starts_at  timestamptz NOT NULL,
    ends_at    timestamptz NOT NULL,
    routers    text[] NOT NULL DEFAULT '{}',
    locations  text[] NOT NULL DEFAULT '{}',
    created_by text NOT NULL,
    reference  text, -- What another system calls it.
    CHECK (starts_at < ends_at)
);
CREATE UNIQUE INDEX maintenance_reference ON maintenance (reference);
CREATE INDEX maintenance_end ON maintenance (ends_at);
CREATE TABLE held_alerts (
    rule_id    bigint NOT NULL REFERENCES alert_rules ON DELETE CASCADE,
    anomaly_id bigint NOT NULL REFERENCES anomalies ON DELETE CASCADE,
    PRIMARY KEY (rule_id, anomaly_id)
);

-- Sessions that went down during maintenance, and that a rule kept quiet about.
CREATE TABLE held_sessions (
    rule_id   bigint NOT NULL REFERENCES alert_rules ON DELETE CASCADE,
    collector text NOT NULL,
    peer_id   text NOT NULL,
    ts        timestamptz NOT NULL,
    PRIMARY KEY (rule_id, collector, peer_id)
);

-- What rules raised, for the page that shows it live.
CREATE TABLE alert_log (
    id          bigserial PRIMARY KEY,
    rule_id     bigint NOT NULL,
    rule        text NOT NULL,
    destination text NOT NULL,
    type        text NOT NULL,
    status      text NOT NULL,
    severity    text NOT NULL,
    title       text NOT NULL,
    ts          timestamptz NOT NULL,
    about       text NOT NULL,
    alike       text NOT NULL, -- Alerts of one minute that share it are shown as one.
    anomaly_id  bigint NOT NULL
);
CREATE INDEX alert_log_ts ON alert_log (ts);
CREATE INDEX alert_log_rule ON alert_log (rule_id, id);

-- What rules opened at destinations that keep alerts open until they hear of the
-- end. When a rule stops watching, somebody has to tell them.
CREATE TABLE sent_alerts (
    rule_id        bigint NOT NULL, -- Which may not exist any more.
    destination_id bigint NOT NULL REFERENCES alert_destinations ON DELETE CASCADE,
    about          text NOT NULL,
    event          jsonb NOT NULL, -- As it was sent. The end must look the same.
    close_since    timestamptz,    -- Set when the destination has to be told.
    next_attempt   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (rule_id, destination_id, about)
);
CREATE INDEX sent_alerts_close ON sent_alerts (next_attempt) WHERE close_since IS NOT NULL;

CREATE TABLE audit_log (
    id     bigserial PRIMARY KEY,
    ts     timestamptz NOT NULL DEFAULT now(),
    actor  text NOT NULL,
    action text NOT NULL,
    target text NOT NULL DEFAULT '',
    ip     text NOT NULL DEFAULT '',
    detail jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_log_actor ON audit_log (actor, id);
CREATE INDEX audit_log_action ON audit_log (action, id);
CREATE INDEX audit_log_ts ON audit_log (ts);

-- Tells every server that something changed, so that open pages can follow.
CREATE FUNCTION announce_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('bgpx_live', json_build_object('topic', TG_ARGV[0])::text);
    RETURN NULL;
END $$;
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON collectors FOR EACH STATEMENT EXECUTE FUNCTION announce_change('network');
CREATE TRIGGER live_settings AFTER DELETE OR UPDATE OF settings_at, revoked_at ON collectors FOR EACH STATEMENT EXECUTE FUNCTION announce_change('collectors');
CREATE TRIGGER live AFTER INSERT OR UPDATE OF state OR DELETE ON collector_keys FOR EACH STATEMENT EXECUTE FUNCTION announce_change('joining');
CREATE TRIGGER live_names AFTER UPDATE ON collector_keys FOR EACH ROW WHEN ((OLD.name, OLD.location) IS DISTINCT FROM (NEW.name, NEW.location)) EXECUTE FUNCTION announce_change('joining');
CREATE TRIGGER live AFTER UPDATE ON collector_joining FOR EACH STATEMENT EXECUTE FUNCTION announce_change('joining');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON peers FOR EACH STATEMENT EXECUTE FUNCTION announce_change('network');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON anomalies FOR EACH STATEMENT EXECUTE FUNCTION announce_change('anomalies');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON anomaly_kinds FOR EACH STATEMENT EXECUTE FUNCTION announce_change('anomalies');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON anomaly_scope FOR EACH STATEMENT EXECUTE FUNCTION announce_change('anomalies');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON monitors FOR EACH STATEMENT EXECUTE FUNCTION announce_change('anomalies');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON lookup_policy FOR EACH STATEMENT EXECUTE FUNCTION announce_change('lookups');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON router_names FOR EACH STATEMENT EXECUTE FUNCTION announce_change('network');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON router_places FOR EACH STATEMENT EXECUTE FUNCTION announce_change('lookups');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON netbox FOR EACH STATEMENT EXECUTE FUNCTION announce_change('lookups');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON theme FOR EACH STATEMENT EXECUTE FUNCTION announce_change('theme');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON neighbors FOR EACH STATEMENT EXECUTE FUNCTION announce_change('collectors');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON locations FOR EACH STATEMENT EXECUTE FUNCTION announce_change('collectors');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON as_names FOR EACH STATEMENT EXECUTE FUNCTION announce_change('names');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON communities FOR EACH STATEMENT EXECUTE FUNCTION announce_change('names');
CREATE TRIGGER live AFTER INSERT OR UPDATE ON public_communities_load FOR EACH STATEMENT EXECUTE FUNCTION announce_change('names');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON maintenance FOR EACH STATEMENT EXECUTE FUNCTION announce_change('alerts');
CREATE TRIGGER live AFTER INSERT OR UPDATE ON public_as_names_load FOR EACH STATEMENT EXECUTE FUNCTION announce_change('names');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON public_vrfs FOR EACH STATEMENT EXECUTE FUNCTION announce_change('vrfs');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON vrfs FOR EACH STATEMENT EXECUTE FUNCTION announce_change('vrfs');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON vrf_targets FOR EACH STATEMENT EXECUTE FUNCTION announce_change('vrfs');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON alert_destinations FOR EACH STATEMENT EXECUTE FUNCTION announce_change('alerts');
CREATE TRIGGER live AFTER DELETE ON alert_log FOR EACH STATEMENT EXECUTE FUNCTION announce_change('alerts');
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON alert_rules FOR EACH STATEMENT EXECUTE FUNCTION announce_change('alerts');
