# API and agents

Everything that the web interface does goes through the API, so other tools can
do it too. The description is at `/api/v1/openapi.json` and `.yaml`, and under
**API reference** in the interface.

## Sign in

Send an API key with every request:

```sh
curl -H "Authorization: Bearer $KEY" "https://bgp.example.net/api/v1/routes/routers?address=192.0.2.1"
```

People make keys under **Settings**. Administrators make shared keys, which
belong to nobody, under **Administration**. A key can look only, or do what its
owner may do, but never administer the site. Without a key a request can do what
guests may do. [Access](ACCESS.md) has the details.

## Questions and where to ask them

| Question | Operation |
| --- | --- |
| How does the network reach this address? | `GET /routes/routers?address=` |
| What changed on this route, and on how many routers? | `GET /routes/versions?family=&nlri=` |
| Which routers have a problem? | `GET /routers?problems=true` |
| Why did this router choose that path? | `GET /routes/router?address=&router=` |
| Why do two routers differ? | `GET /routes/compare?address=&router=&with=` |
| Which routes match? | `GET /routes/destinations?q=`, one entry for each destination |
| What changed, and when? | `GET /routes/history?q=` |
| What is different since last night? | `GET /diff?q=&from=&to=` |
| What looks wrong? | `GET /anomalies?status=open` |
| What if this router goes away? | `GET /insights/what-if?router=` |

`GET /routes/routers` also has the answer in words, under `answer`: a headline
and a list of what is worth knowing, the worst first. That suits a chat bot or a
ticket.

Add `at=2026-01-31T14:00:00Z` to look at the past, and `vrf=NAME` to look inside
a VRF. Lists come in pages: send `next_cursor` back as `cursor`. One caller gets
20 requests a second, with bursts of 100, and 8 at the same time. After a 429,
wait as long as `Retry-After` says.

Routes come with `community_meanings`: what their standard and large communities
mean, from your own list, the public one, and the standards. Set your own on the
page "Communities" or with `/communities/own`. `GET /communities?community=`
explains any others.

`GET /theme` gives the colors of the site to anybody. Administrators change them
with `PUT /theme`, or without colors go back to the default.

Lists of routes, destinations and changes say in `vrfs` which VRFs of the
catalog import a route, at most three, and in `vrf_count` how many do. Limited
accounts learn only of their own.

Other systems can also write: VRFs (`/vrfs/import`), AS names, community
meanings, peers, monitors, and [planned maintenance](MONITORING.md).

## AI agents

The server speaks the Model Context Protocol (MCP) at `/mcp`, over Streamable
HTTP. For Claude Code:

```sh
claude mcp add --transport http bgpexplorer https://bgp.example.net/mcp \
  --header "Authorization: Bearer $KEY"
```

Other agents need the same address and header. Then ask, for example, "Why does
Frankfurt send 192.0.2.0/24 through another upstream than Paris, and since when?"

| Tool | What it answers |
| --- | --- |
| `lookup_route` | How the routers reach a destination, in words and data. The place to start |
| `explain_router`, `compare_routers` | Why a router chose its path, and why two differ |
| `search_routes` | Any search that the search field understands |
| `route_history`, `compare_times` | What changed |
| `list_anomalies`, `list_routers`, `overview` | What looks wrong, and the state of the network |
| `what_if` | What a router or a network takes with it |
| `find_vrfs`, `public_view` | The VRF catalog, and what public sources say |

- **The tools change nothing.** Give an agent a key that can only look.
- **The same rules apply.** A tool asks the API with the key it got, so roles,
  limited views and rate limits hold for agents too. Browser sessions do not
  count at `/mcp`.
- **Results are short.** Long lists are cut and say so, and results have a link
  that people can open.
- **What an agent reads leaves the network** if its model runs elsewhere. Decide
  who may connect one, and to which VRFs.
- `BGPX_DISABLE_MCP=true` turns it off.

Agents without MCP find their way with `/llms.txt`.
