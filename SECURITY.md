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
| A stolen collector | Its key or certificate allows writing under its own name only. It cannot read routes, but it knows its settings: its routers and locations, and the passwords of its BGP sessions. **Revoke** cuts it off within seconds and withdraws everything it sent, also under names of routers that it made up. Change those passwords then |
| Somebody pretends to be a collector | A new collector can do nothing but ask, until an administrator accepts its key, which it proves in the TLS handshake. Before that it reaches no more than one small question, limited in rate, number and size, and never the program that takes routes. Asking is off until somebody turns it on, and can be limited to ranges |
| Somebody pretends to be the server | Collectors know the key of the server, or its authority, and talk to nobody else. So peers and their passwords go only there |
| A leaked one-time code | It works once, for a day unless asked otherwise and never longer than a week, and only for the name it was made for. Only its hash is stored. Its use is in the audit log, and it can be deleted |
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
- Let only your routers reach 179 and 11019. BMP has no authentication of its
  own, so the network has to provide it.
- Compare the key before you accept a collector. Its name can be chosen by anybody.
- If collectors have certificates, keep `pki/ca.key` offline.
