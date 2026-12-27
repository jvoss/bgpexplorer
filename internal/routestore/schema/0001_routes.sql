-- History is stored like video: changes, and now and then a snapshot of the
-- whole table. State at time T is the last snapshot before T with the later
-- changes applied. When several collectors watch one router, only one copy is
-- kept here.
CREATE TABLE IF NOT EXISTS route_events (
    -- When the server stored the row. Alert rules follow this, not seq, so that
    -- changes a collector held back during an outage are not missed.
    inserted_at      DateTime64(6, 'UTC') DEFAULT now64(6) CODEC(Delta, ZSTD(1)),
    INDEX idx_inserted inserted_at TYPE minmax GRANULARITY 4,
    INDEX idx_seq seq TYPE minmax GRANULARITY 1,
{{columns}}
)
ENGINE = MergeTree
PARTITION BY toDate(fromUnixTimestamp64Nano(toInt64(seq), 'UTC'))
ORDER BY (family, prefix_addr, prefix_len, nlri, rd, collector, peer_id, path_id, seq)
SETTINGS non_replicated_deduplication_window = 10000, ttl_only_drop_parts = 1, default_compression_codec = 'ZSTD(3)';

-- Snapshots. Full ones are cut daily, and thinned to weekly ones with age.
-- Partial ones hold the routes of one peer, from when its collector took over
-- recording a router from another collector.
CREATE TABLE IF NOT EXISTS route_snapshots (
    taken            DateTime64(6, 'UTC') CODEC(Delta, ZSTD(1)),
    full             UInt8,
{{columns}}
)
ENGINE = MergeTree
PARTITION BY (full, toDate(taken))
ORDER BY (family, prefix_addr, prefix_len, nlri, rd, collector, peer_id, path_id)
SETTINGS ttl_only_drop_parts = 1, default_compression_codec = 'ZSTD(3)';

-- The live table, with every collector's copy. A withdrawal is a newer row
-- with withdrawn = 1.
CREATE TABLE IF NOT EXISTS rib (
{{columns}}
)
ENGINE = ReplacingMergeTree(seq, withdrawn)
PARTITION BY family
ORDER BY (family, prefix_addr, prefix_len, nlri, rd, collector, peer_id, path_id)
SETTINGS allow_experimental_replacing_merge_with_cleanup = 1, default_compression_codec = 'ZSTD(1)';

CREATE MATERIALIZED VIEW IF NOT EXISTS rib_mv TO rib AS
SELECT * EXCEPT inserted_at FROM route_events;

-- When a collector's copy of a peer became the one that history records. What
-- it said before that and before copied is void from ts on: a partial snapshot
-- has replaced it. The collector may have missed changes in between.
CREATE TABLE IF NOT EXISTS takeovers (
    ts        DateTime64(6, 'UTC'),
    copied    DateTime64(6, 'UTC'),
    collector LowCardinality(String),
    peer_id   LowCardinality(String)
) ENGINE = MergeTree ORDER BY (ts, collector, peer_id) TTL toDateTime(ts) + INTERVAL 3 YEAR;

-- Full snapshots that are complete.
CREATE TABLE IF NOT EXISTS keyframes (
    ts   DateTime64(6, 'UTC'),
    rows UInt64
) ENGINE = MergeTree ORDER BY ts;

CREATE TABLE IF NOT EXISTS churn_1m (
    minute    DateTime('UTC') CODEC(Delta, ZSTD(1)),
    collector LowCardinality(String),
    peer_id   LowCardinality(String),
    family    LowCardinality(String),
    announces UInt64,
    withdraws UInt64
)
ENGINE = SummingMergeTree
PARTITION BY toYYYYMM(minute)
ORDER BY (minute, collector, peer_id, family)
SETTINGS non_replicated_deduplication_window = 10000; -- A batch that is sent again counts once.

CREATE MATERIALIZED VIEW IF NOT EXISTS churn_1m_mv TO churn_1m AS
SELECT toStartOfMinute(changed_at) AS minute, collector, peer_id, family,
       countIf(withdrawn = 0) AS announces, countIf(withdrawn = 1) AS withdraws
FROM route_events
GROUP BY minute, collector, peer_id, family;

-- Which AS originated a prefix, and since when. Baseline for hijack detection.
CREATE TABLE IF NOT EXISTS prefix_origins (
    family      LowCardinality(String),
    prefix_addr IPv6,
    prefix_len  UInt8,
    origin_as   UInt32,
    first_seen  SimpleAggregateFunction(min, DateTime64(6, 'UTC')),
    last_seen   SimpleAggregateFunction(max, DateTime64(6, 'UTC'))
)
ENGINE = AggregatingMergeTree
ORDER BY (family, prefix_addr, prefix_len, origin_as);

CREATE MATERIALIZED VIEW IF NOT EXISTS prefix_origins_mv TO prefix_origins AS
SELECT family, prefix_addr, prefix_len, origin_as, min(changed_at) AS first_seen, max(changed_at) AS last_seen
FROM route_events
WHERE withdrawn = 0 AND origin_as != 0 AND family IN ('ipv4-unicast', 'ipv6-unicast')
GROUP BY family, prefix_addr, prefix_len, origin_as;

-- What collectors last said about the size of their tables, so that nobody has
-- to count them. Only the newest report about a peer counts. It has a row
-- without a family, for a peer without routes.
CREATE TABLE IF NOT EXISTS table_sizes (
    collector LowCardinality(String),
    peer_id   String,
    family    LowCardinality(String),
    routes    UInt64,
    seq       UInt64
)
ENGINE = ReplacingMergeTree(seq)
ORDER BY (collector, peer_id, family);

-- What routers last counted themselves, each for one of its tables. Only the
-- newest report about a peer counts.
CREATE TABLE IF NOT EXISTS router_counts (
    collector LowCardinality(String),
    peer_id   String,
    kind      LowCardinality(String), -- "table", "used", or why updates were dropped.
    family    LowCardinality(String), -- Empty for all together.
    value     UInt64,
    held      Nullable(UInt64), -- How many the collector had then, if that can be compared.
    seq       UInt64
)
ENGINE = ReplacingMergeTree(seq)
ORDER BY (collector, peer_id, kind, family)
TTL toDateTime(intDiv(seq, 1000000000)) + INTERVAL 7 DAY;

-- What routers had dropped by each minute, for charts. These totals only grow,
-- until a session or its router starts anew.
CREATE TABLE IF NOT EXISTS router_drops_1m (
    minute    DateTime('UTC') CODEC(Delta, ZSTD(1)),
    collector LowCardinality(String),
    peer_id   LowCardinality(String),
    kind      LowCardinality(String),
    value     UInt64 CODEC(Delta, ZSTD(1)),
    seq       UInt64
)
ENGINE = ReplacingMergeTree(seq)
PARTITION BY toYYYYMM(minute)
ORDER BY (collector, peer_id, kind, minute);

CREATE MATERIALIZED VIEW IF NOT EXISTS router_drops_1m_mv TO router_drops_1m AS
SELECT toStartOfMinute(toDateTime(intDiv(seq, 1000000000), 'UTC')) AS minute, collector, peer_id, kind, value, seq
FROM router_counts
WHERE family = '' AND kind NOT IN ('table', 'used');

-- What takes a read of the whole live table, prepared for pages as JSON.
CREATE TABLE IF NOT EXISTS summaries (
    name String,
    at   DateTime64(3, 'UTC'),
    body String CODEC(ZSTD(3))
)
ENGINE = ReplacingMergeTree(at)
ORDER BY name
TTL toDateTime(at) + INTERVAL 7 DAY;

-- Table sizes, sampled every minute.
CREATE TABLE IF NOT EXISTS rib_counts (
    ts        DateTime('UTC') CODEC(Delta, ZSTD(1)),
    collector LowCardinality(String),
    peer_id   LowCardinality(String),
    family    LowCardinality(String),
    routes    UInt64,
    standby   UInt8 -- Another collector speaks for this view.
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(ts)
ORDER BY (ts, collector, peer_id, family);

-- What monitors measured, for comparison with the past and for charts.
CREATE TABLE IF NOT EXISTS monitor_values (
    monitor Int64,
    ts      DateTime('UTC') CODEC(DoubleDelta, ZSTD),
    subject LowCardinality(String),
    value   Float64 CODEC(Gorilla, ZSTD)
) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (monitor, subject, ts);

-- What public vantage points said about the prefixes that monitors follow.
CREATE TABLE IF NOT EXISTS outside_updates (
    ts          DateTime64(3, 'UTC') CODEC(Delta, ZSTD),
    prefix_addr IPv6,
    prefix_len  UInt8,
    withdrawn   UInt8,
    collector   LowCardinality(String),
    peer        LowCardinality(String),
    peer_as     UInt32,
    path        Array(UInt32) CODEC(ZSTD)
) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (prefix_addr, prefix_len, ts);
