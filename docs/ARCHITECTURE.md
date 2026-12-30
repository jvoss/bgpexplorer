# Architecture

## Data flow

```
router --BGP/BMP--> collector --gRPC, mutual TLS--> server --> ClickHouse
                     decode           batches       (ingest)
                     compare
                     spool on disk                  server --> PostgreSQL
                                                    (api, jobs)
```

**Collectors** hold sessions, decode routes, and drop announcements that change
nothing. What is left is numbered, written to a spool on disk, and sent. A batch
leaves the spool when the server confirms it. A batch that arrives twice is
stored once. Routes that change more often than `bgp.flap_limit` are summed up,
so one bad router cannot flood everybody else.

The first change after a quiet time is sent within half a second, and those that
follow collect for five seconds: a write costs the database much the same for one
change as for thousands, and makes files in five tables. If storing takes longer than
half a second, they collect ten times as long as that, up to 15 seconds, so slow storage
rests most of the time. They also collect longer while earlier ones still wait, so that
little is left to catch up with after an outage. The start and end of a session never wait.

A new collector makes a key of its own and asks to join. Until an administrator
approves that key, the connection ends in the TLS handshake with a short answer
(`internal/join`), and gRPC never sees it. Afterwards the key is checked at the start
of each connection and whenever something about the collector changes, so revoking it
works at once.

**The server** is one program with three roles:

| Role | Does | Replicas |
| --- | --- | --- |
| `ingest` | Takes batches and stores them | Any number |
| `api` | Web interface, API, live updates | Any number |
| `jobs` | Detection, monitors, alerts, snapshots, clean-up | Any number, one of them works. A lock in PostgreSQL chooses it |

**ClickHouse** holds everything about routes. **PostgreSQL** holds everything
that people edit, and tells all replicas what has changed with `NOTIFY`.

## Storage

History works like video: changes, and now and then a full picture. The state at
time T is the last snapshot before T with the later changes on top. So the size
depends on how much changes, not on how often somebody looks.

| Table | Holds |
| --- | --- |
| `route_events` | Every change, sorted by prefix, partitioned by day |
| `route_snapshots` | Daily snapshots, thinned to weekly ones with age |
| `rib` | The live table |
| `churn_1m`, `rib_counts`, `router_drops_1m`, `monitor_values` | Numbers for charts, small enough to keep for years |
| `table_sizes` | How many routes each session has, as collectors report it |
| `router_counts` | What routers count themselves, as BMP reports it |
| `summaries` | Totals and rankings for pages, prepared by a job |
| `prefix_origins` | Which AS has announced a prefix, since when |
| `outside_updates` | What the internet said about monitored prefixes, and no others |

Old days are dropped as whole partitions, which costs next to nothing.

**Work on the whole live table.** The daily snapshot and the removal of withdrawn
routes copy it. On four cores that went at 600,000 and 230,000 routes a second,
so it takes hours with billions of routes. Both have twelve hours and use at
most four threads, which leaves the rest for lookups. A snapshot shows the table
at the moment it began. One that does not complete is never used, and the next
attempt removes it. Withdrawn routes stay until they are a tenth of an address
family, because they cost little before that.

**Redundant collectors.** A router can peer with two collectors. The live table
has both copies, so that the loss of one shows no gap. History has one: a single
collector records each router, and the other takes over when it goes away. At
that moment its copy is written into history, and replaces what it said before
(`takeovers`).

**Order and time.** Every change carries the time at which the collector saw it,
and the newest wins, whenever it arrives. So a collector may deliver hours late
without spoiling what is newer. Work that must not miss late changes, such as
detection, goes by the time of arrival. A collector whose clock is ahead of the
server is refused, and its clock never goes back.

**Short breaks** store only what differs. When a session ends, its collector keeps
what it knows of the routes for `BGPX_HOLD_ROUTES_MINUTES`, and says so. The server
leaves the routes where they are and shows the session as down. If the router is
back in time, the new session goes on with the same table: every route names the
session that began it (`table_id`). The collector sends what changed and, once the
router has sent all address families, the fingerprints of routes that did not
come back (`missing_routes`). It does not take the router's End-of-RIB at its word: a
router that has just started says it after seconds, and then sends most of its table.
So it counts once hardly any new route has come for a minute, or when all are back, and after
five minutes in any case. Only the collector decides whether a table goes on,
and says it in the same ordered stream as the routes. It starts a new one after it
restarted or lost changes, and if an older server got them in between. A few minutes
after each return, a job compares the number of stored routes with what the
collector has. If they differ, `bgpx_table_mismatches_total` counts it and the next
session starts a new table.

**Lost sessions** withdraw their routes when that time is over, through a queue (`sweeps`). A job takes
many at once, because each pass reads the whole live table. Such a withdrawal keeps
the attributes and the session, which tells it from one that the router sent. Alert
rules skip it. Once the router's new table is complete, a second withdrawal without
a session notes what did not come back.

**Revoked and removed collectors** lose every route that carries their name, whatever
they said about routers and time (`collector_purges`). This starts when their
connection has ended, and repeats once for what was still on its way. One that is let
in again has to start anew, so that it sends whole tables and not only changes.

## From routes to answers

- `internal/bestpath` ranks paths and says why one wins.
- `internal/perspective` builds each router's point of view. It finds out which
  router owns a next hop, follows it from router to router, and groups routers
  that do the same.
- VRFs are matched by route target, so one session per router is enough for any
  number of VRFs. Nobody has to configure the VRFs of a router.

## Scale

- **No page waits for a read of the whole live table.** With 100 million routes one
  takes many seconds. A job prepares totals and rankings one after the other
  (`internal/summary`): every minute in a small network, and from about one full table
  on every few minutes, because each total reads all routes. What is ready together is saved with one insert. Pages say when
  they were counted.
- **Looking up routes never uses a summary.** Search, a prefix, a router and
  history read the routes themselves, by key where they can.
- A session that drops and returns costs a few rows and not its whole table twice.
- Collectors report the sizes of their tables, so nobody counts them. Detection
  that runs twice a minute reads by key too.
- Lists are paged, searched and sorted on the server where they can grow without
  limit: routes, changes, routers, people, groups, anomalies and logs. Pages
  never load the sessions of the whole network. `/routers` adds them up,
  `/peers?router=` lists those of one router.
- The history of a route is put together in ClickHouse. The same change on a
  thousand routers is one entry.
- Views on standby reach ClickHouse as one value, because there are as many as
  there are sessions when every router has two collectors.
- Browsers are told what kind of thing has changed, never the data, and ask again
  only for what is on the screen, at a limited rate.
- `scripts/loadtest 1000000 4` sends four full tables of a million routes through
  a collector and a server, and times typical queries. `scripts/loadtest 1000000 2 50`
  multiplies them to 100 million, and fails when a page with totals takes more
  than half a second.

## When something breaks

| Failure | What happens |
| --- | --- |
| A session drops for a moment | Its routes stay, for five minutes unless you change it. Only what is different afterwards is stored |
| A router floods, flaps or sends nonsense | Its session is limited or closed. Others go on |
| The server is away | Collectors go on and keep changes on disk. Nothing is lost. Once `spool.max_bytes` is reached, their sessions wait and are set up again later |
| ClickHouse is away or hangs | The server stays up, says so on every page, and answers what does not need routes. Collectors wait |
| PostgreSQL is away or hangs | The API says so and recovers by itself. Collectors keep their peers |
| A collector dies | Its routes are marked as the last known state. A second collector for the same routers takes over their history |
| A webhook fails | The rule keeps its place and continues later |

`make pause S=clickhouse` and similar commands let you watch this in the lab.
