# BGP Explorer

**Ask your whole network one question: where does it go?**

Type an address. In a second you see how every one of your routers reaches it,
where the traffic leaves, what changed last night, and why Frankfurt and New York
disagree. In plain words, with the evidence one click below.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/tour-dark.gif">
  <img alt="Searching, opening a route, going back in time, and reading what changed" src="docs/images/tour.gif">
</picture>

A looking glass shows one router at a time. BGP Explorer listens to all of them,
over BGP or BMP, remembers every change, and explains it to the engineer on call,
to the support desk, and to your scripts and AI agents.

## What you get

### An answer, not a table

> 30 routers use 4 different exits. The most common is Lumen (AS3356) at fra-edge1.
> 361 of 361 vantage points on the internet see it, from the same origin as your
> routers.

Press `/` anywhere and type an address. The top of the page says where the traffic
leaves, whether the route is stable and who originates it. If you turn on outside
sources, it also says how the internet sees it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/route-dark.png">
  <img alt="All routers that have a route to 1.1.1.1, by location" src="docs/images/route.png">
</picture>

### Every router's side of the story

Read the same route by location, by path or by router, or as a map that draws
hundreds of routers that do the same as one stream. Locations whose routers differ
come first. Click any line for all attributes, how the router decided, and the path
from router to router until it leaves your network. Communities that you have named
show their meaning wherever they appear.

Put any two routers side by side and read why they differ. Take the answer of one as
text, the way a looking glass prints it, or press **Copy for a ticket**.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/compare-dark.png">
  <img alt="Two routers side by side, with the reason why they differ" src="docs/images/compare.png">
</picture>

### A time machine

Drag the timeline to any second within the retention time and the whole page goes
back with it: routes, paths, VRFs, exits. Or compare two moments and see only the
difference.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/past-dark.png">
  <img alt="A route as it was at a past moment, and what is different now" src="docs/images/past.png">
</picture>

Every route has a history that says field by field what changed: this community
came, that one went, the path grew by one AS. The same change on a thousand
routers is one entry. Narrow it to one router to see its own story.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/history-dark.png">
  <img alt="The history of a route, field by field" src="docs/images/history.png">
</picture>

**Changes** shows the whole network live. Click a change for what was before and
after.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/changes-dark.png">
  <img alt="Changes as they happen, one of them opened" src="docs/images/changes.png">
</picture>

Collectors in pairs do not double the history, because each change is
stored once.

### Every VPN from one session

IPv4 and IPv6 unicast, labeled unicast, VPNv4, VPNv6, EVPN and VPLS. Route targets
tell which VRF a route belongs to, so a collector needs one session with a route
reflector and none for each VRF.

Every route says which routing table it is in, wherever it appears: the global
table, or the VRF, with its route target and distinguisher. Search inside one VRF,
or see which ones talk to each other.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/vrfs-dark.png">
  <img alt="Inside one VRF, with a search that stays in it" src="docs/images/vrfs.png">
</picture>

### Know before the phone rings

Checks for hijacks, leaks, RPKI and ASPA violations, mass withdrawals, flapping,
moving MAC addresses, customer VRFs that leak into each other and more. Each can be
turned off. Routers that use different exits are normal, and are not reported.

Add conditions of your own: a peer that loses a fifth of its routes, a path that
must not change, a community that must be there. Alerts go to webhooks,
Alertmanager, Alerta, chat, paging tools and Kafka, and wait during planned work.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/monitors-dark.png">
  <img alt="Monitors for your own conditions" src="docs/images/monitors.png">
</picture>

### Look before you leap

**What if** shows what happens before you shut down a router or a transit: which
destinations move, where to, and which have no other way.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/what-if-dark.png">
  <img alt="What happens without one edge router" src="docs/images/what-if.png">
</picture>

### Your prefixes, as the world sees them

Follow your public prefixes live through RIPE RIS, compare any public route with
what others see, and look up names and registrations in public sources. All of it is off until you turn it on, and
private addresses never leave.

### Made for machines too

The web interface uses the same [API](docs/API.md) that you can. AI agents connect
to the built-in MCP server and ask the same questions, with the rights of the key
you give them and no way to change anything. Other systems can post planned
maintenance, VRFs and names. NetBox tells which device owns an address and where
your routers are. Prometheus gets metrics that do not grow with your tables.

### Easy on the eyes, at a desk or on call

Light and dark follow the system, or are switched with one click. Tables are dense,
open details beside the list, and work with the keyboard. Boxes for routers search
as you type, so they work with thirty routers or hundreds. The pages fit a phone at
three in the morning.

Administrators choose the colors: one of the prebuilt themes, or your own with a
preview and a warning when something would be hard to read.

### Built for a provider's network

- **Collectors where your routers are.** Start one with the address of the server,
  and click Approve. No certificates to copy and no file to write. They call home over one
  mutually authenticated connection, and keep changes on disk while the server is
  away. One click cuts a collector off.
- **Safe to peer with.** Collectors never announce a route. A router that floods,
  flaps or hangs is contained, and the site stays up.
- **Everyone sees what they should.** Single sign-on, groups, guests without an
  account, and customers who see only their VRFs.
- **Live.** Nobody has to press reload.
- **Long lists stay fast.** Routes, routers, changes and logs are searched, sorted
  and paged on the server.
- **Peers without restarts.** Static peers or whole address ranges, set in the
  interface or by the API.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/home-dark.png">
  <img alt="The start page" src="docs/images/home.png">
</picture>

The pictures show the simulated network of the lab, with its staged incidents. On
GitHub they are light or dark, as you have set it there.

## Try it

You need Docker and make.

```sh
make dev        # databases, server, two collectors and simulated routers
make help       # everything else, and the settings of the lab
```

Then open <http://localhost:8080> and sign in as `admin` with the password
`explorethelab`. The lab stages an incident every minute. It listens on this
machine only. `make dev BIND=0.0.0.0` opens it to others.

## Run it for real

| Where | How |
| --- | --- |
| One machine with Docker | `./setup.sh bgp.example.net`, then `docker compose up -d`. Databases included |
| Your own hosts and databases | Two small containers: a server, and a collector wherever your routers are |
| Kubernetes | A Helm chart, with replicas, network policies, and scraping and rules for Prometheus |

[Installing](docs/INSTALL.md) has the steps for each. Then connect collectors in the web
interface, on this machine or any other, such as a server in Kubernetes with
collectors in Docker.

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
| [Installing](docs/INSTALL.md) | Docker Compose, single containers, Kubernetes, upgrades |
| [Settings](docs/SETTINGS.md) | Every setting of the server and the collector |
| [Routers](docs/ROUTERS.md) | Router configuration, static and dynamic peers, locations, what each session type can show |
| [Access](docs/ACCESS.md) | Accounts, single sign-on, guests, groups and API keys |
| [API and agents](docs/API.md) | Keys, useful operations, the MCP server for AI agents |
| [Monitoring and integrations](docs/MONITORING.md) | Anomalies, monitors, alerts, outside sources, NetBox, Prometheus |
| [Sending alerts elsewhere](docs/DESTINATIONS.md) | Discord, Slack, Teams, PagerDuty, Alertmanager, Alerta, webhooks and Kafka, step by step |
| [Architecture](docs/ARCHITECTURE.md) | Data flow, storage, scale, behavior in outages |
| [Security](SECURITY.md) | Threat model and how to report a problem |
| [Contributing](CONTRIBUTING.md) | How to report, propose and change things |
| [AGENTS.md](AGENTS.md) | Rules for people and agents who change the code |

## Contributing and license

Reports, ideas and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) says
how to start. BGP Explorer is open source under the [Apache License 2.0](LICENSE).
