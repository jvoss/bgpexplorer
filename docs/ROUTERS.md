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

## Examples

Replace `192.0.2.10` with the collector and `64500` with your AS.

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
```

The tests run real sessions against FRRouting. The other examples follow the
vendors' documentation and have not been run against real devices here.

## Peers

First [add a collector](INSTALL.md#collectors), under "Collectors". It has the AS
number that your routers peer with.

A peer is one address, or a range from which any router may connect. A dynamic
peer of `10.0.0.0/24` covers a whole site. Manage them on the same page or with
`/api/v1/neighbors`. Changes reach the collectors at once, and other sessions
stay up. Peers from a collector's YAML file are shown there too, but can be
changed only in the file.

Collectors never connect to a router unless a peer says so (`connect`). MD5
passwords, TTL security, families, ADD-PATH and hold time can be set for each.

## Locations

A location is a name that several routers can share. It is found in this order:

1. The location set on the router.
2. The location of the peer that admitted it.
3. The most specific source range under "Collectors", or `locations` in the YAML.

A router without a location works like any other. It is only missing from views
by location. `location:Frankfurt` in the search shows what is there.

## Other addresses of a router

Next hops are often loopbacks. Routers behind a BGP or BMP session usually tell
the address themselves. Where they do not, add it to the peer, so that a trace
can follow a next hop to the router that owns it.
