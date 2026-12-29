# Monitoring and integrations

## Anomalies

Detectors run every half minute. Turn kinds on and off under Anomalies. Those
that lack data, such as RPKI, say so and stay quiet.

- **Internet routing:** a new origin, a more specific prefix from another AS,
  RPKI invalid, route leaks, AS paths that ASPA records forbid, unassigned
  address space, and private or overly long prefixes.
- **Your own prefixes:** one that is RPKI invalid, or that has lost its ROA.
  More specific prefixes that stay inside a valid one are only a note, unless a
  router is seen passing them on to another network. That needs BMP with the
  Adj-RIB-Out.
- **Inside the network:** many routers changing their exit at once, next hops on
  a router that is gone, a lost default route, a table that shrinks or grows.
  Routers that leave at another place than their neighbors are off by default,
  because in most networks that is normal.
- **Stability:** flapping routes and sessions, update storms, lost sessions,
  silent collectors, and noisy updates: a route whose communities, MED or any
  other attribute keeps changing while its AS path and next hop stay the same.
  The anomaly names the attributes.
- **VPN and EVPN:** route targets of different customers on one distinguisher,
  unknown route targets, duplicate addresses, moving MAC addresses.

**Only your own networks.** Whoever carries the whole internet table also sees
every leak and flap of others. Under **Anomalies**, **Choose what to watch** has a
switch to look only at your networks. Yours is what your AS numbers announce, which
you mark under **AS names**, and the prefixes that you list there. It does not
matter who announces them, so a hijack of yours still shows. Each kind can also
have a scope of its own. Sessions, routers, table sizes, filters, VRFs and EVPN are
always watched, because they are about your own equipment. Narrowing the scope
resolves what is open about others. Where an anomaly has more routes than it
lists, it stays open for up to a day, because one of yours may be among them.

An anomaly that lasts, such as a lost session, resolves by itself when it is
over. One that marks an event, such as a changed origin, stays open for a day.
While a check cannot run, for example because the database is away, what it
found before stays open. While an anomaly is open, its severity only rises.

Changes that a collector kept during an outage are checked when they arrive.

## Monitors

A monitor is a condition of your own on any search:

| Kind | Example |
| --- | --- |
| Count | Any peer loses a fifth of its routes within ten minutes, or has more than a million |
| Change | The AS path, origin, next hop, communities or presence of chosen routes changes |
| Policy | Every customer route carries a community, or none leaves to a certain AS |
| Update rate | A router sends far more changes than usual |
| Your prefixes on the internet | Somebody else announces them, they disappear, or go through the wrong upstream |

The last kind follows [RIPE RIS Live](https://ris-live.ripe.net) and keeps only
updates for the prefixes that you name or that your AS announces.

**When your prefixes appear or disappear.** Start from the preset of that name
under **Monitors** and enter your AS number. Without prefixes it follows all that
the AS announces, up to 1,000. With prefixes it watches those, and what the AS
announces inside them.

- A prefix that the internet has not seen from your AS before is a finding for an
  hour. What is there when the monitor starts is not.
- A prefix that fewer vantage points see than you allow is a finding until enough
  see it again. After a week without it, one that you did not name yourself counts
  as given up.

It needs RIS Live, which tells within seconds, and RIPEstat, which says what is
there at the start. RIPEstat is asked about 20 prefixes every five minutes, so a
larger network has its turn over several rounds. To be told, add an alert rule for
the monitor with the events `open` and `resolved`.

## Alerts

A rule picks anomalies, monitors, sessions or route changes, and sends them to a
destination or only to the Alerts page, which updates by itself. Destinations:
webhooks (signed JSON), Alertmanager, Alerta, PagerDuty, Slack and what
understands its format such as Mattermost, Microsoft Teams, Discord, and Kafka.
[Sending alerts elsewhere](DESTINATIONS.md) sets up each of them step by step.

**Rules about route changes** tell what differs, not that a session ended. While a
router is away they stay quiet, because nobody knows what became of its routes.
When it is back and its table is complete, they tell which routes changed and which
did not return. After five minutes without it, or once its routes are withdrawn if
[you keep them for longer](SETTINGS.md), a rule about withdrawals tells once how
many of its routes went with the router, and names ten. The first table of a new
router is not a change. To hear that a session ended, add a rule for router
sessions. A withdrawal matches a rule if the route did before.

If a destination fails, the rule keeps its place and goes on from there later.
Nothing is skipped.

**Clearing.** The list on the Alerts page is shared. Operators can clear one alert,
those of one rule, or all. That changes nothing else: an anomaly stays open, and so
does an incident at a destination.

**Pausing or deleting a rule** ends what it opened in PagerDuty, Alertmanager and
Alerta, because nobody would report the end any more. If a destination does not
answer, this is tried again for a day. A rule that is turned on again starts from
that moment.

**Maintenance.** Plan work under Alerts for routers, locations or everything.
Alerts about them wait. At the end, those that are still true are sent, also
sessions that did not come back. The others are dropped. Rules about route changes are not affected.

Other systems can plan it too, with an API key that has the operator role:

```sh
curl -X POST https://bgp.example.net/api/v1/maintenance \
  -H "Authorization: Bearer $BGPX_KEY" -H 'Content-Type: application/json' \
  -d '{"reference": "CHG0042", "name": "Replace line card",
       "starts_at": "2027-02-01T22:00:00Z", "ends_at": "2027-02-02T02:00:00Z",
       "routers": ["fra-edge1", "192.0.2.7"], "locations": ["Amsterdam"]}'
```

`reference` is what your system calls the work. Posting it again changes the same
entry. `DELETE /api/v1/maintenance/by-reference/CHG0042` ends or cancels it.
Routers can be named or given by address. `unknown` in the answer lists what
matches no router or location, so that a typo does not go unnoticed.

## Insights

- **Your prefixes:** RPKI state of everything you announce, what to do about it,
  and ROAs that allow more than you announce.
- **Neighbor networks:** what each transit and peer brings, and how many
  destinations only it can reach.
- **What if:** which destinations move, where to, and which have no other known
  path when a router or a network goes away. It compares local preference and
  path length, and counts destinations, not traffic. Paths that no router
  reports cannot be seen: BMP or ADD-PATH make the answer better.
- **Peering candidates:** networks that you reach through others although you
  meet them at an exchange. Needs PeeringDB.

Mark your networks under AS names. Until then the AS numbers of the peered
routers count as yours.

## Outside sources

An administrator turns these on under Administration, Outside sources. All are
free and need no account. Private addresses are never sent unless you allow it,
and you can restrict lookups to ranges.

| Source | What it adds | Where |
| --- | --- | --- |
| RIPEstat | Who sees a prefix, and by which paths | Page of a route, monitors |
| Route Views | The same from other collectors | Page of a route, monitors |
| RIS Live | Changes of your prefixes as they happen | Monitors |
| Registries (RDAP) | Who holds an address block | Page of a route |
| IRR Explorer | Route objects, and whether they match reality | Page of a route |
| PeeringDB | Networks, their policies and exchanges | Peering candidates in Insights |

The page of a route says in one line whether the internet sees it from the same
origin. Under **Seen from outside** it compares prefix, origin and AS path length
with those of your routers, and lists through which networks each side reaches the
origin. That counts every vantage point. The paths are a sample from all collectors.

To add one, implement `PrefixSource` or `ASSource` in `internal/sources` and
list it in `Builtin`.

RPKI data, AS names, community names and unassigned space are loaded as whole
lists, so no lookup leaves the network. See [Settings](SETTINGS.md#data-to-load).

## NetBox

Under Administration, NetBox. Give an address, a token that may only read, and
the ranges that NetBox knows about. Next hops, router addresses and prefixes in
these ranges then show their device, interface, description, tenant and site.

NetBox can also say where routers are, so that nobody has to map them by hand.
Choose the field that holds your name for a place: the site, the location inside
it, the site group, the region, the facility, or a custom field of the site or
the device. **Preview locations** shows the result before you save.

- A router is found by the address of its session, or by its other addresses.
- A location that is set here, on a peer or by address range, always comes first.
- Locations are copied, not read live, so they stay when NetBox is down. New
  routers are looked up within a minute, the others as often as you choose.
- If NetBox suddenly knows fewer than half of the routers, nothing changes and
  the page says so. **Sync now** applies it anyway.
- The token must be able to read devices, virtual machines and sites.

## Prometheus

The server serves metrics on port 9100, collectors on the port in
`metrics.listen`. No metric has a label for a route, so their number does not
grow with the tables. The most useful ones:

| Metric | Tells |
| --- | --- |
| `bgpx_dependency_up` | Whether the databases answer |
| `bgpx_collector_connected` | Whether each collector is connected |
| `bgpx_sessions` | Router sessions by state |
| `bgpx_routes`, `bgpx_destinations` | Table sizes by family |
| `bgpx_ingest_lag_seconds` | How far the server is behind the collectors |
| `bgpx_table_mismatches_total` | Tables that went on after a short session drop and turned out not to match what the collector has. It should stay at 0. The next drop sends such a table again |
| `bgpx_history_bytes`, `bgpx_history_oldest_timestamp_seconds` | Space and reach of the time machine |
| `bgpx_open_anomalies` | Open anomalies by severity |
| `bgpx_alert_deliveries_total` | Alerts sent and failed |
| `bgpx_api_request_duration_seconds` | Speed of the API |
| `bgpx_collector_spool_bytes` | What a collector still has to deliver |
| `bgpx_collector_routes_lost_total` | Changes dropped because the spool was full |

[rules.yaml](../deploy/helm/bgpexplorer/files/rules.yaml) has alerting rules. The
Helm chart installs them and the scraping with `monitoring`.
