# Security

Report problems privately, not in a public issue: on GitHub under Security,
"Report a vulnerability".

## What it protects

Routing tables show a network's customers, structure and weak spots. The
databases also hold BGP passwords, tokens and people's names.

| Threat | Answer |
| --- | --- |
| A router sends broken or endless data | Limits for prefixes, message sizes and memory per session, RFC 7606 handling, damping. A failure stays within its session |
| Somebody injects routes | Collectors accept only configured peers, with MD5 and TTL security where the router supports them. They never announce anything |
| A stolen collector | Its key or certificate allows writing under its own name only. It cannot read routes, but it knows its settings: its routers and locations, and the passwords of its BGP and BMP sessions, which include those of peers that belong to all collectors. **Revoke** cuts it off within seconds and withdraws everything it sent, also under names of routers that it made up. Change those passwords then |
| Somebody pretends to be a collector | A new collector can do nothing but ask, until an administrator approves its key, which it proves in the TLS handshake. Before that it reaches no more than one small question, limited in rate, number and size, and never the program that takes routes. Asking can be limited to ranges or turned off |
| Somebody pretends to be the server | A collector remembers the key of the server that approved it, and talks to no other, so peers and their passwords go only there. The first contact is the weak point, as with SSH: somebody in between could accept the collector in the place of your server. It would then get routes, but no password that you stored. You notice, because the collector never appears on your page, or its log shows another server key than the page. With `BGPX_SERVER_KEY` it takes no other server from the start. Collectors of the Helm chart need none, because the server has to prove that it knows their pass |
| A leaked pass | Only the Helm chart uses them. A pass is derived from `BGPX_SECRET_KEY` and lets in one name. **Revoke** or **Remove** ends it for good, also if the collector is let in again later. Whoever can read the environment of the pods can read the secret key itself. It is proven for one collector and one server and never sent, so listening does not reveal it |
| Reading more than allowed (OWASP API1, API3, API5) | Every operation declares a role. Limits of guests and groups are part of each query. Tests walk every operation as every role |
| Stolen sessions and forged requests | Cookies are `__Host-`, HttpOnly and SameSite=Strict, writes need the site's own origin, sessions are stored as hashes and end after a time without use |
| Guessing passwords | Argon2id, limits per address and account, the same answer for unknown names |
| Overload (API4) | Limits per caller, page sizes, query time and memory, and separate limits for guests |
| Requests to inside addresses (API7) | Webhooks reach public addresses only, checked after name resolution, unless `BGPX_WEBHOOK_ALLOW` names the range. Redirects are not followed |
| Leaking plans to outside sources | Nothing is asked unless a source is on, private addresses never unless allowed, and ranges can restrict it further |
| Script injection | A strict content security policy without inline scripts, no outside resources |
| Secrets in the database | BGP passwords, tokens and webhook secrets are encrypted with `BGPX_SECRET_KEY`. They are never returned |
| Supply chain | Few dependencies, locked versions, distroless images with a list of contents, signed origin of releases, actions pinned by hash |

## What you have to do

- Serve the web interface with TLS.
- Keep the metrics port, 9100 and 9101, inside. It has no authentication.
- Let only your routers reach 179 and 11019. Many routers cannot protect BMP with a
  password, so the network has to.
- Compare both keys before you approve a collector. Its name can be chosen by anybody.
- If the whole internet can reach port 7443, limit who may ask under **Who may ask**,
  or turn it off once your collectors are in. Strangers could fill the list.
- If collectors have certificates, keep `pki/ca.key` offline.
