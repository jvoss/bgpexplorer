# Routers

## Which session shows what

| Session | What you see |
| --- | --- |
| BGP | The best path of each destination, as the router would announce it |
| BGP with ADD-PATH | All paths that the router offers |
| BMP, Adj-RIB-In | Everything each neighbor sent to the router, before or after policy |
| BMP, Loc-RIB (RFC 9069) | What the router chose and uses |

A plain BGP session is enough to start with. BMP Loc-RIB gives the most faithful
answer to "what does this router do", because nothing filters it.

A collector never announces routes, so a session cannot attract traffic. Peer as
iBGP, so that LOCAL_PREF and the other internal attributes are included, and make
the collector a route reflector client. Otherwise a router keeps back what it
learned from other iBGP routers.

## Vendors

BGP works with every router. BMP differs:

| System | BMP | Loc-RIB | Password for BMP |
| --- | --- | --- | --- |
| Cisco IOS XR | Yes | Newer releases | Not documented |
| Cisco IOS XE | Yes | Not documented | Not documented |
| Juniper Junos | Yes | From 19.2R1 | MD5 |
| Nokia SR OS | From 16.0.R1 | Not documented | Not documented |
| Arista EOS | Yes | Yes | MD5 |
| Huawei VRP | Yes | Yes | MD5 |
| FRRouting | Yes | Yes | No |

"Not documented" means that we did not find it in the vendor's documentation.
Your release may differ. Where there is no Loc-RIB, use BMP for what the
neighbors sent, and a BGP session for what the router chose.

## Examples

Replace `192.0.2.10` with the collector, `64500` with your AS, and `10.0.0.1`
with the router. Leave out the families that you do not use.

The tests run real sessions against FRRouting. The other examples follow
documentation, and have not been run against real devices here. Check them
against the guide of your release, and please tell us what you had to change.

### Cisco IOS XR

```
route-policy COLLECTOR-OUT
  pass
end-policy
router bgp 64500
 neighbor 192.0.2.10
  remote-as 64500
  update-source Loopback0
  address-family ipv4 unicast
   route-reflector-client
   route-policy COLLECTOR-OUT out
  !
  address-family vpnv4 unicast
   route-reflector-client
  !
  address-family l2vpn evpn
   route-reflector-client
```

BMP, with one line for each neighbor to watch:

```
bmp server 1
 host 192.0.2.10 port 11019
 update-source Loopback0
router bgp 64500
 neighbor 198.51.100.1
  bmp-activate server 1
```

### Cisco IOS XE

```
router bgp 64500
 neighbor 192.0.2.10 remote-as 64500
 neighbor 192.0.2.10 update-source Loopback0
 address-family ipv4
  neighbor 192.0.2.10 activate
  neighbor 192.0.2.10 route-reflector-client
 exit-address-family
 address-family vpnv4
  neighbor 192.0.2.10 activate
  neighbor 192.0.2.10 send-community both
  neighbor 192.0.2.10 route-reflector-client
 exit-address-family
```

BMP:

```
router bgp 64500
 bmp server 1
  address 192.0.2.10 port-number 11019
  activate
 exit-bmp-server-mode
 neighbor 198.51.100.1 bmp-activate all
```

IOS and IOS XE send communities only when `send-community` says so. Without
`both` or `extended`, route targets are missing and routes match no VRF.

### Nokia SR OS

In the MD-CLI:

```
/configure router "Base" bgp group "COLLECTOR" peer-as 64500
/configure router "Base" bgp group "COLLECTOR" cluster cluster-id 10.0.0.1
/configure router "Base" bgp group "COLLECTOR" family ipv4 true
/configure router "Base" bgp group "COLLECTOR" family vpn-ipv4 true
/configure router "Base" bgp group "COLLECTOR" family evpn true
/configure router "Base" bgp neighbor "192.0.2.10" group "COLLECTOR"
```

BMP:

```
/configure bmp admin-state enable
/configure bmp station "COLLECTOR" admin-state enable
/configure bmp station "COLLECTOR" connection station-address ip-address 192.0.2.10
/configure bmp station "COLLECTOR" connection station-address port 11019
/configure router "Base" bgp monitor admin-state enable
/configure router "Base" bgp monitor route-monitoring post-policy true
/configure router "Base" bgp monitor station "COLLECTOR" { }
```

Without `route-monitoring`, SR OS tells only which peers are up.

### Juniper Junos

```
set protocols bgp group COLLECTOR type internal
set protocols bgp group COLLECTOR local-address 10.0.0.1
set protocols bgp group COLLECTOR cluster 10.0.0.1
set protocols bgp group COLLECTOR neighbor 192.0.2.10
set protocols bgp group COLLECTOR family inet unicast
set protocols bgp group COLLECTOR family inet-vpn unicast
set protocols bgp group COLLECTOR family evpn signaling
set protocols bgp group COLLECTOR family l2vpn signaling
```

BMP:

```
set routing-options bmp station COLLECTOR station-address 192.0.2.10
set routing-options bmp station COLLECTOR station-port 11019
set routing-options bmp station COLLECTOR connection-mode active
set routing-options bmp station COLLECTOR route-monitoring loc-rib
```

With a password for BMP:

```
set routing-options bmp station COLLECTOR authentication-algorithm md5
set routing-options bmp station COLLECTOR authentication-key "THE-PASSWORD"
```

### Arista EOS

```
router bgp 64500
   neighbor 192.0.2.10 remote-as 64500
   neighbor 192.0.2.10 update-source Loopback0
   neighbor 192.0.2.10 route-reflector-client
   neighbor 192.0.2.10 send-community
   address-family evpn
      neighbor 192.0.2.10 activate
```

BMP:

```
router bgp 64500
   bgp monitoring
   monitoring station COLLECTOR
      update-source Loopback0
      connection address 192.0.2.10
      connection mode active port 11019
      export-policy received routes pre-policy
      export-policy bgp rib bestpaths
```

`authentication-key` under the station sets a password.

### FRRouting

```
router bgp 64500
 neighbor 192.0.2.10 remote-as 64500
 address-family ipv4 unicast
  neighbor 192.0.2.10 route-reflector-client
  neighbor 192.0.2.10 addpath-tx-all-paths
 exit-address-family
 address-family l2vpn evpn
  neighbor 192.0.2.10 activate
  neighbor 192.0.2.10 route-reflector-client
 exit-address-family
 bmp targets COLLECTOR
  bmp connect 192.0.2.10 port 11019 min-retry 1000 max-retry 30000
  bmp monitor ipv4 unicast loc-rib
  bmp stats interval 60000
```

`bmp import-vrf-view NAME` under the targets adds the table of a VRF. FRRouting
leaves out the next hop of IPv4 routes that it learned over IPv6 (RFC 8950), so
none is shown. Its development version has that fixed.

### What a router says about its sessions

"Network" shows it with the sessions of a router, as far as the router tells:

- **Why a session ended**, such as "maximum number of prefixes reached" or the
  message that somebody left with a shutdown.
- **The description of a neighbor** in the configuration of the router. FRRouting
  sends it.
- **The software** that the router runs.
- **What the router counts:** routes in a table, routes in use, rejected prefixes
  and loops. That needs statistics, which most routers send only when told to, on
  FRRouting with `bmp stats interval`. FRRouting counts the routes that it
  received only with `soft-reconfiguration inbound` for the neighbor.

When the router counts a table, the collector notes how many routes it has at the
same moment. A difference of more than 1% is shown as a warning. The two are
compared only for families whose whole table has arrived, so a router that sends
just a part raises none.

"Statistics" next to a router opens its own page: table sizes, route changes, what
the router rejected or dropped over time, its least stable routes and its session
log. All but the drops are there for BGP sessions too.

### VRFs over BMP

A VRF needs no route targets and no entry under "VRFs" to be found. Its name
comes with the Loc-RIB, so turn that on for each VRF. FRRouting sends it from
version 10.0. Then `vrf:NAME` searches it on every router that has a VRF of this
name. Without a name, the distinguisher stands in. One like `0:5` is a number
that the router made up, so it appears as `0:5 on ROUTER`.

An address is looked up in the global table first. If that has no route and one
VRF does, the answer is about this VRF and says so. If several do, you choose.

## Peers

First [connect a collector](INSTALL.md#collectors), under "Collectors". It has the AS
number that your routers peer with.

A peer is one address, or a range from which any router may connect. A dynamic
peer of `10.0.0.0/24` covers a whole site. Manage them on the same page or with
`/api/v1/neighbors`. Changes reach the collectors at once, and other sessions
stay up. Peers from a collector's YAML file are shown there too, but can be
changed only in the file.

Collectors never connect to a router unless a peer says so (`connect`). TTL
security, families, ADD-PATH and hold time can be set for each.

## IPv4 routes over IPv6 next hops

A collector tells every router that it understands them (RFC 8950). Turn the same on
at the router, which FRRouting calls `neighbor … capability extended-nexthop`.
FRRouting offers it only in a session over IPv6, so let it peer with an IPv6 address
of the collector. Otherwise it names itself as the next hop.

Over BMP, a router can leave out such a next hop. Then pages say that it does not
report one.

## When a session drops

You see at once that the session is down. Its routes stay for five minutes, marked
as the last known ones, because most sessions are back by then with the same routes.
So a restart of a router or its BGP daemon does not fill the history, and sets off
no alert about routes. Alerts about the session are sent at once.

When the router is back and has sent its table, the history shows only what is
different. If it stays away, its routes are withdrawn, as of the moment when the
session ended. That happens at once when a router reports over BMP that a neighbor
of its own went down, or when a session is closed or removed in BGP Explorer.

`BGPX_HOLD_ROUTES_MINUTES` on the server changes the time for all collectors. With 0,
routes go as soon as their session ends. A router that does not send End-of-RIB after
its table has its old routes sorted out five minutes after its return. After
End-of-RIB, the collector waits until no new routes have come for a minute, because a
router that has just started often says it too early.

## Sessions that are gone for good

A session or table that you took off a router stays in the list as down, because
nobody but you knows that it was meant. Click its state under **Routers**, for
example "2 of 5 down", and choose **Remove**. If the router reports it again, it comes back by itself.

## Protecting sessions

A collector accepts only the addresses that its peers name, and a peer can also
require an AS number. On top of that:

| Protection | BGP | BMP |
| --- | --- | --- |
| Password (TCP MD5) | Yes | Yes, if the router can |
| TTL security (GTSM) | Yes | No |

A range shares one password. From an address with a password, the collector's
kernel drops everything that is not signed with it, before the session opens.
A more specific peer inside such a range needs a password too.

Linux has room for about 150 passwords on a port. If a collector says that there is
no room for more, raise `net.core.optmem_max` on its machine with `sysctl`, or give a
range one password.

BMP is not encrypted, and neither is BGP. Keep collectors close to their routers,
on a management network. The way from there to the server is always encrypted.

## Routers that share traffic

| How the router reports | What you see |
| --- | --- |
| BMP with Loc-RIB | Every path in use. How much traffic each carries is not reported |
| BGP | Its best path. That it shares traffic cannot be seen |
| BGP with ADD-PATH | Every path it offers, and which one is likely in use. ADD-PATH does not tell which are |

## Names

The name of a router is the first of these that there is:

1. The name that somebody gave it here: Routers, choose the router, Edit.
2. The name of the peer that admits this one address.
3. What the router calls itself: the BGP hostname capability, or the system name
   in BMP. FRRouting sends it by itself. Many routers do not send it over BGP.
4. The address it connects from.

A name given here belongs to that address. So two routers that both call
themselves `localhost` can be told apart, and one router that connects from two
addresses can have one name. Sessions stay up. Routes stored before, and their
history, take the new name within about a minute. Values that monitors measured
for each router, and anomalies that were raised before, keep the old one.

Alert rules, monitors and planned maintenance that name the router follow. If
another router still has the old name, lists keep both, and a search such as
`router:localhost` stays as it is, because it can name one only.

## Locations

A location is a name that several routers can share. It is found in this order:

1. The location set on the router.
2. The location of the peer that admitted it.
3. The most specific source range under "Collectors", or `locations` in the YAML.

A router without a location works like any other. It is only missing from views
by location. `location:Frankfurt` in the search shows what is there.

The page of a route lists locations first, those whose routers differ on top.
That is a hint to look, not a fault. As long as no router has a location, the page
lists paths instead. Under "Locations" it then offers to group routers by the
beginning of their names, such as `fra` of `fra-pe1`. That is a guess for this
visit only, and is not saved.

## Other addresses of a router

Next hops are often loopbacks. Routers behind a BGP or BMP session usually tell
the address themselves. Where they do not, add it to the peer, so that a trace
can follow a next hop to the router that owns it.
