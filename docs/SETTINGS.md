# Settings

## Server

The server reads environment variables. Each one can also be read from a file:
set `BGPX_POSTGRES_DSN_FILE` instead of `BGPX_POSTGRES_DSN`. Lists are separated
by commas. Administrators see what is in effect under Administration, Server
settings. Secrets are not shown there.

### Needed

| Setting | Meaning |
| --- | --- |
| `BGPX_CLICKHOUSE_DSN` | ClickHouse, for routes and history |
| `BGPX_POSTGRES_DSN` | PostgreSQL, for everything else |
| `BGPX_SECRET_KEY` | A random text of at least 32 characters: `openssl rand -base64 32`. It encrypts stored passwords and tokens, and the key that the server proves itself with to collectors |
| `BGPX_TLS_CERT`, `BGPX_TLS_KEY` | Certificate of the web interface, unless a proxy ends TLS |

### Listening

| Setting | Default | Meaning |
| --- | --- | --- |
| `BGPX_ROLES` | `api,ingest,jobs` | What this process does. Split them to scale |
| `BGPX_HTTP_LISTEN` | `:8080` | Web interface and API |
| `BGPX_ALLOW_PLAIN_HTTP` | `false` | Let people sign in over plain HTTP, with cookies that anybody on the way can read. For tests only. Behind a proxy that ends TLS, set `BGPX_PUBLIC_URL` instead |
| `BGPX_TRUSTED_PROXIES` | | Ranges whose `X-Forwarded-For` is believed |
| `BGPX_INGEST_LISTEN` | `:7443` | Where collectors connect |
| `BGPX_INGEST_ALLOW_INSECURE` | `false` | Take collectors without certificates. For tests only |
| `BGPX_METRICS_LISTEN` | `127.0.0.1:9100`, in the image `0.0.0.0:9100` | Prometheus metrics, `/healthz` and `/readyz` |
| `BGPX_INGEST_CA`, `BGPX_INGEST_CERT`, `BGPX_INGEST_KEY` | | Certificates, for collectors that use them instead of joining with a key |
| `BGPX_SERVER_ADDRESS` | the host of `BGPX_PUBLIC_URL`, with the port of `BGPX_INGEST_LISTEN` | Where collectors reach the server, such as `bgp.example.net:7443`. The web interface shows it under Collectors. Set it if they use another name or port than people do, such as that of a load balancer |
| `BGPX_COLLECTOR_IMAGE` | the one of this release | The image that the web interface tells people to run, if you have a registry of your own |

### History

| Setting | Default | Meaning |
| --- | --- | --- |
| `BGPX_HOLD_ROUTES_MINUTES` | `5` | How long the last known routes of a router stay after its session has ended, 60 at most. If it returns in time, only what differs is stored. 0 withdraws them at once |
| `BGPX_RETENTION_DAYS` | `90` | How far back the time machine goes |
| `BGPX_SNAPSHOT_DAILY_DAYS` | `7` | How long daily snapshots are kept before they thin out to weekly ones. More makes old times faster to open and takes more space |
| `BGPX_HISTORY_MAX_GB` | `0` | Drop the oldest days when history grows beyond this. 0 means no limit |
| `BGPX_STATS_RETENTION_DAYS` | `730` | Table sizes, change rates and what monitors measured |
| `BGPX_PUBLIC_RETENTION_DAYS` | `90` | What the internet said about your monitored prefixes |
| `BGPX_AUDIT_RETENTION_DAYS` | `400` | The audit log |

### Data to load

Each source is a file or an `https://` address, and is off until you name one.

| Setting | Meaning |
| --- | --- |
| `BGPX_RPKI_SOURCE` | JSON of a validator: rpki-client, Routinator, or `https://console.rpki-client.org/vrps.json`. ASPA records in it are used too |
| `BGPX_RPKI_REFRESH_MINUTES` | How often to load it. Default `20` |
| `BGPX_AS_NAMES_SOURCE` | Names of public AS numbers, daily. `https://ftp.ripe.net/ripe/asnames/asn.txt` |
| `BGPX_COMMUNITIES_SOURCE` | What communities of other networks mean, daily. `https://codeload.github.com/NLNOG/lg.ring.nlnog.net/tar.gz/refs/heads/main` |
| `BGPX_UNASSIGNED_SPACE_SOURCES` | Address space that nobody was given, every six hours. `https://www.team-cymru.org/Services/Bogons/fullbogons-ipv4.txt` and the same with `ipv6` |

### Signing in

[Access](ACCESS.md) explains how these work together.

| Setting | Default | Meaning |
| --- | --- | --- |
| `BGPX_PUBLIC_URL` | | Address of the site as people type it. Needed for OpenID Connect. With `https://`, cookies are always secure |
| `BGPX_ADMIN_PASSWORD` | | Password of the first administrator, at least 12 characters and without the name in it. Only used while there are no accounts. Changing it later does nothing |
| `BGPX_ADMIN_USER` | `admin` | Name of the first administrator |
| `BGPX_OIDC_ISSUER`, `BGPX_OIDC_CLIENT_ID`, `BGPX_OIDC_CLIENT_SECRET` | | The identity provider |
| `BGPX_OIDC_NAME` | `single sign-on` | Text on the button |
| `BGPX_OIDC_SCOPES` | `profile,email,groups` | |
| `BGPX_OIDC_NAME_CLAIM`, `BGPX_OIDC_GROUPS_CLAIM` | `preferred_username`, `groups` | Where to find the name and the groups |
| `BGPX_PROXY_AUTH_USER_HEADER`, `BGPX_PROXY_AUTH_GROUPS_HEADER`, `BGPX_PROXY_AUTH_FROM` | | Headers of a proxy that signs people in, and the ranges it connects from |
| `BGPX_SSO_ADMINS`, `BGPX_SSO_OPERATORS`, `BGPX_SSO_VIEWERS` | | Groups that get each role |
| `BGPX_DISABLE_PASSWORD_LOGIN` | | `true` leaves single sign-on as the only way in, `false` always allows passwords. Empty leaves it to the switch under Administration, People |
| `BGPX_SSO_FORGET_DAYS` | `180` | Forget accounts from single sign-on that were not used for so long |
| `BGPX_DISABLE_PERSONAL_API_KEYS` | `false` | Only administrators make API keys |
| `BGPX_API_KEYS_WITHOUT_EXPIRY` | `false` | Allow keys that never expire |
| `BGPX_DISABLE_MCP` | `false` | Turn off the read-only tools for AI agents at `/mcp`. See [API and agents](API.md) |
| `BGPX_API_KEYS_PAUSE_DAYS` | `0` | Pause a personal key when its owner has not signed in for so long. 0 means never |

### Detection and alerts

| Setting | Default | Meaning |
| --- | --- | --- |
| `BGPX_FLAP_CHANGES` | `10` | Changes of one route within ten minutes that count as flapping, or as noisy updates when the path stays the same |
| `BGPX_STORM_PER_MINUTE` | `1000` | Below this many changes a minute, a session is never called a storm |
| `BGPX_TRANSIT_FREE_ASNS` | the well-known ones | Networks that buy no transit, to recognize route leaks |
| `BGPX_WEBHOOK_ALLOW` | | Private ranges that alert destinations may be in, except Kafka |
| `BGPX_KAFKA_BROKERS` | | Brokers for alerts to Kafka, `host:port`. [Step by step](DESTINATIONS.md#kafka) |
| `BGPX_KAFKA_TLS` | `false` | Encrypt the connection to them |
| `BGPX_KAFKA_USERNAME`, `BGPX_KAFKA_PASSWORD` | | An account there, if they ask for one |
| `BGPX_KAFKA_MECHANISM` | `scram-sha-512` | How to sign in: `plain`, `scram-sha-256` or `scram-sha-512` |

What to look for is not set here but in the web interface, under Anomalies.

## Collector

A collector that you [approve in the web interface](INSTALL.md#collectors) is managed
there, and needs only the first of these variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `BGPX_SERVER` | needed | Host and port of the server |
| `BGPX_SERVER_KEY` | the one of the server that approves it | The key that the server has to show, `SHA256:…` |
| `BGPX_COLLECTOR_NAME` | the name of the machine | The name that it asks for. The administrator decides |
| `BGPX_DATA_DIR` | `/var/lib/bgpx` | For its private key, its settings, and changes that wait for the server |
| `BGPX_SPOOL_MAX_GB` | 10 | How much may wait. Once full, the sessions wait too |
| `BGPX_METRICS_LISTEN` | `127.0.0.1:9101` | Prometheus metrics. `off` for none |

Otherwise it reads one YAML file. A key that it does not know is an error.
`bgpx-collector -check -config FILE` checks the file.

| Key | Default | Meaning |
| --- | --- | --- |
| `id` | needed | Name of the collector, the same as in its certificate. Without certificates, the name that it asks for |
| `location` | | For routers without a location of their own |
| `locations` | | Name of a location, and the source ranges of its routers |
| `server.address` | needed | Host and port of the server |
| `server.ca`, `server.cert`, `server.key` | | Files with certificates. Without them, the collector joins with a key of its own and is approved in the web interface. What the file does not set for BGP and BMP is managed there |
| `server.fingerprint` | | Like `BGPX_SERVER_KEY` |
| `server.pass_file` | | A file that lets it in without an approval, from `bgpx-server collector-pass NAME FILE`. The Helm chart uses it |
| `server.name` | from the address | Name to expect in the server's certificate |
| `server.insecure` | `false` | No TLS. For tests only |
| `spool.dir` | needed | Where changes wait until the server has them |
| `spool.max_bytes` | 10 GiB | Once full, the sessions wait until the server has taken some |
| `metrics.listen` | | Prometheus metrics, for example `127.0.0.1:9101` |
| `bgp.asn`, `bgp.router_id` | | Turn BGP on |
| `bgp.listen` | port 179, IPv4 and IPv6 | |
| `bgp.max_prefixes` | 5,000,000 | Limit for each table, against routers that never stop. All tables of a router together may hold four times as many |
| `bgp.flap_limit` | 30 | Changes of one route in a minute before they are summed up. Below 0 every change is recorded |
| `bgp.neighbors` | | Peers in the file, see below. They can also be managed in the web interface |
| `bmp.listen` | | Turn BMP on, for example `0.0.0.0:11019` |
| `bmp.routers` | | Routers that may connect: `name`, `address`, `location`, `addresses`, `password_file` |
| `bmp.idle_timeout` | | Close silent sessions. Set it only if routers send statistics |

A neighbor has `address` (or a range for dynamic peers), `name`, `asn`,
`local_asn`, `password_file`, `families`, `location`, `addresses`, `add_path`,
`hold_time`, `connect`, `port` and `ttl_security`.
