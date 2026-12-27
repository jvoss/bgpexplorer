# For people and agents who change this code

## Layout

| Path | What is there |
| --- | --- |
| `cmd/` | `bgpx-server`, `bgpx-collector`, `bgpx-sim` (lab only). Thin, no logic |
| `internal/speaker`, `bmp`, `bgpdecode` | Sessions and decoding |
| `internal/collector` | Compare, spool, send |
| `internal/join`, `pki` | How a new collector asks to join, keys and certificates |
| `internal/ingest`, `routestore` | Receive and store routes. All ClickHouse queries are in `routestore` |
| `internal/metastore` | All PostgreSQL queries |
| `internal/summary` | Totals that pages show, prepared by a job |
| `internal/perspective`, `bestpath` | How routers reach a destination |
| `internal/detect`, `monitor`, `alert`, `jobs` | Anomalies, conditions, notifications |
| `internal/api` | HTTP operations, and the MCP tools for agents, which call them |
| `internal/sources`, `netbox`, `rpki` | Data from outside |
| `internal/sim`, `deploy/dev` | The lab |
| `deploy/compose` | Everything on one machine with Docker. `make compose-test` tries it |
| `deploy/helm` | The chart for Kubernetes, and databases and isolation to go with it. `make chart-test` tries it in a real cluster |
| `web/` | The interface: React, TypeScript, Vite |

[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) explains how they fit together.

## Commands

```sh
make dev          # start the lab, or update it
make lint         # Go and web linters, type checks
make test         # every test, with coverage limits
make generate     # after any change to the API
```

Node is not needed: `scripts/node` runs it in a container. `scripts/devdb up`
starts the databases for the Go tests, and
`eval "$(scripts/devdb env)" && go test ./internal/api` tests one package.
The web tests answer from `web/src/test/recorded.json`. After an answer of the
API has changed its shape, `scripts/record URL PASSWORD` records the lab again,
with a pattern as third argument only the answers whose names match. The tests
need the monitors, rules and people of the present recording, which a new lab
lacks.

## Rules

- **Test with the real thing.** Tests use real ClickHouse and PostgreSQL, and
  real BGP sessions. `go test -tags interop ./internal/interop` peers with
  FRRouting. Do not mock a database.
- **Coverage** is at least 85% for each Go package and for the web code.
- **A bug gets a test first** that fails without the fix.
- **Every operation goes through `add`** in `internal/api`, with a role. Guests
  and limited groups can use only what `limitedOps` lists. Put an operation
  there only if all its routes are filtered by the scope of the caller.
- **Never put input into SQL text.** Use the parameters of `query` in
  `routestore`, and `$1` in `metastore`.
- **Think of a provider's whole network:** hundreds of routers, thousands of VRFs
  and people, millions of routes. Page and search on the server, do not load a
  whole table into Go. What needs a look at every route is a job in
  `internal/summary`, never a query that a page waits for. Looking up a route is
  always live.
- **No label with a route, prefix or person in metrics.**
- **Nothing leaves the network by itself.** Outside sources are off by default
  and ask `Set` first, which keeps private addresses inside.
- **Bound everything that a router or a remote service controls:** size, time,
  memory, count.
- **Different is not wrong.** Routers with different exits are normal. Do not
  raise an anomaly for it.
- **Live, not polled.** A new table that pages show needs a trigger in the
  migration and an entry in `USES` in `web/src/lib/live.tsx`.
- **Settings** go into `internal/server/config.go` and `docs/SETTINGS.md`. A test
  compares the two.
- **Schema files freeze with a release.** Until the first tag `v…`, edit them in
  place. After it, add a file with the next number to `metastore/migrations` or
  `routestore/schema`, and never touch a released one: `scripts/schema-frozen`
  checks it. Each runs once. While an upgrade rolls out, the old version still
  runs against the new schema, so add first, and remove in a later release.
  ClickHouse has no transactions: write statements that can be repeated.

## Style

- Go: `golangci-lint` decides. Comments say why, not what.
- TypeScript: strict, no `any`.
- Text on screen: short sentences in plain words, sentence case, and what to do
  next when something is empty or fails. Never color alone.
- Commits: [Conventional Commits](https://www.conventionalcommits.org).
