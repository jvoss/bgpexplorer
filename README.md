# bgpexplorer

A looking glass and route explorer for service provider networks. Routers peer
with small collectors over BGP, or send BMP. bgpexplorer keeps what every router
sees, how it changed, and shows it from the point of view of each router.

- **Every table over one session.** IPv4 and IPv6 unicast, labeled unicast,
  VPNv4, VPNv6, EVPN and VPLS. VRF membership comes from route targets, so a
  collector needs one peering per router and none per VRF.
- **How the network reaches a destination.** Routers that do the same are one
  row, whether there are five or five hundred. Traces follow the traffic from
  router to router and show where it leaves.
- **A time machine.** Look at any destination or VRF as it was at any second
  within the retention time.
- **Anomalies, monitors and alerts.** Origin changes, RPKI, leaks, flapping,
  storms, lost sessions and more, plus conditions of your own. Alerts go to
  webhooks, Alertmanager, Alerta, chat and paging tools, and Kafka.
- **The view from outside.** RIPE RIS Live and public sources for the prefixes
  that you choose, off until you turn them on.
- **NetBox.** Names for next hops and prefixes, for the ranges that you choose.
- **An API for everything.** The web interface uses nothing else. The OpenAPI
  description is under "API reference" and at `/api/v1/openapi.yaml`.

## Try it

You need Docker and make.

```sh
make dev        # databases, server, two collectors and simulated routers
make help       # everything else, and the settings of the lab
```

Then open <http://localhost:8080> and sign in as `admin` with the password
`explorethelab`. The lab stages an incident every minute. It listens on this
machine only. `make dev BIND=0.0.0.0` opens it to others.

## How it fits together

```
routers ==BGP/BMP==> collector --+
                      (spool)    |  mutual TLS
routers ==BGP/BMP==> collector --+--> server --> ClickHouse  routes and history
                      (spool)    |      |
routers ==BGP/BMP==> collector --+      +------> PostgreSQL  peers, VRFs, people, rules
                                        |
                       browsers, tools -+
```

Collectors only listen. They never announce a route. They keep changes on disk
until the server has stored them, so an outage of the server loses nothing.
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) explains the design.

## Documentation

| Page | What it covers |
| --- | --- |
| [Installing](docs/INSTALL.md) | Certificates, server, collectors, Kubernetes, upgrades |
| [Settings](docs/SETTINGS.md) | Every setting of the server and the collector |
| [Routers](docs/ROUTERS.md) | Router configuration, static and dynamic peers, locations, what each session type can show |
| [Access](docs/ACCESS.md) | Accounts, single sign-on, guests, groups and API keys |
| [Monitoring and integrations](docs/MONITORING.md) | Anomalies, monitors, alerts, outside sources, NetBox, Prometheus |
| [Architecture](docs/ARCHITECTURE.md) | Data flow, storage, scale, behavior in outages |
| [Security](SECURITY.md) | Threat model and how to report a problem |
| [AGENTS.md](AGENTS.md) | Rules for people and agents who change the code |
