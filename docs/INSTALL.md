# Installing

BGP Explorer is one server, at least one collector, PostgreSQL 17 and ClickHouse
25.8 or later. Three ways to run them:

| | For |
| --- | --- |
| [Docker Compose](#docker-compose) | One machine, databases included. Start here |
| [One by one](#one-by-one) | Your own databases, several hosts, Podman, or no containers |
| [Kubernetes](#kubernetes) | Many replicas, with a Helm chart |

Whichever it is, [collectors](#collectors) are added in the web interface and run
anywhere: a server in Kubernetes takes collectors in plain Docker.

Each release has images for amd64 and arm64, `ghcr.io/jvoss/bgpx-server` and
`ghcr.io/jvoss/bgpx-collector`. The `Dockerfile` builds the same, targets `server`
and `collector`.
They run as an unprivileged user without a shell.

People need a browser from 2024 or later: Chrome or Edge 123, Safari 17.5,
Firefox 120.

## Docker Compose

A Linux machine with Docker. 4 processors and 8 GB of memory are a sensible start.
Use an SSD, and give it space: history grows with every change.

On x86, ClickHouse needs a processor with AVX2: Intel since 2013, AMD since 2015.
Virtual machines often hide it. If `grep -c avx2 /proc/cpuinfo` says 0, set the
processor type of the machine to `host`, and start it again. Otherwise ClickHouse
stops at once, and `docker compose up` calls it unhealthy.

Take `bgpexplorer-compose.tar.gz` from the
[latest release](https://github.com/jvoss/bgpexplorer/releases), or the folder
[deploy/compose](../deploy/compose). To run your own build, first give it the names in
`compose.yaml`: `docker build --target server -t ghcr.io/jvoss/bgpx-server:0.1.0 .`
and the same with `collector`.

```sh
./setup.sh bgp.example.net     # the name or address that people will type
```

This makes passwords and a first configuration, and prints the next steps:

1. `docker compose up -d --wait`
2. `docker compose exec server /bgpx-server user create ada admin`
3. Open the site, and [connect a collector](#collectors). It can
   run on this machine.
4. Add your routers there too. [Routers](ROUTERS.md) shows what to configure on them.

| To | Do |
| --- | --- |
| Get a certificate that browsers trust | Set `SITE_TLS` in `.env` to your e-mail address, for Let's Encrypt. The name must lead to this machine from the internet, on port 80. For a certificate of your own, change the line `tls` in `Caddyfile` |
| Change a [setting](SETTINGS.md) | Write it into `config/server.env`, then `docker compose up -d` |
| Back up | Keep `secrets/`, `config/` and `.env`. Then `docker compose exec -T postgres pg_dump -U bgpx bgpx > bgpx.sql` for people, peers and rules. History is in the volume `clickhouse` |
| Upgrade | Change the version of the server in `compose.yaml`, then `docker compose up -d --wait`. Then the [collectors](#collectors) |
| See what is wrong | `docker compose ps` and `docker compose logs server` |

Only the ports 80, 443 and 7443 are open to others, and 179 and 11019 of a
collector on the same machine. Docker opens published ports past the rules of `ufw` and `firewalld`.
Set `BIND` in `.env` to listen on one address, and let only your routers reach 179
and 11019.

## One by one

### Server

The least it needs:

```sh
BGPX_POSTGRES_DSN='postgres://bgpx:…@db.example.net/bgpx?sslmode=verify-full'
BGPX_CLICKHOUSE_DSN='clickhouse://bgpx:…@ch.example.net:9440/bgpx?secure=true'
BGPX_TLS_CERT=/etc/bgpx/web.crt
BGPX_TLS_KEY=/etc/bgpx/web.key
BGPX_SECRET_KEY='…'        # openssl rand -base64 32
```

Every setting can also come from a file: `BGPX_POSTGRES_DSN_FILE=/run/secrets/dsn`.
As a container, with those settings in `server.env`, the web certificate in `./tls`,
and your own databases:

```sh
docker run -d --name bgpx-server --restart unless-stopped --read-only --cap-drop ALL \
  --env-file server.env -v "$PWD/tls:/etc/bgpx:ro" -p 443:8080 -p 7443:7443 \
  ghcr.io/jvoss/bgpx-server:0.1.0
```

Podman takes the same options. The user in the image has the ID 65532 and must
be able to read the keys. The program also runs without a container.

The server creates and updates its tables when it starts. Then make the first
administrator. The password is read from standard input:

```sh
bgpx-server user create ada admin      # or: docker exec -i bgpx-server /bgpx-server user …
```

`BGPX_SECRET_KEY` encrypts stored passwords of BGP sessions, tokens and webhook
secrets, and the key that the server shows to collectors. If you lose it, those
have to be entered again. The server also needs a new key for collectors:
**Collectors**, **Replace key**. Then start each collector once with the new key in
`BGPX_SERVER_KEY`. It need not be approved again.

Behind a proxy that ends TLS, leave out the web certificate, set
`BGPX_PUBLIC_URL=https://bgp.example.net`, and name the proxy in `BGPX_TRUSTED_PROXIES`, so that limits apply to the real client. The
proxy must not buffer `/api/v1/stream`, which carries the live updates.

Under **Administration**, **Theme**, choose the colors that everyone sees. Five
themes are ready, and each color can be changed. The page warns when words would
be hard to read.

ClickHouse keeps records about itself, without a limit unless told so, and they can
grow by gigabytes a day. Put [clickhouse.xml](../deploy/compose/clickhouse.xml) into
`/etc/clickhouse-server/config.d/` of your own ClickHouse, if nothing else uses these
records. The routes have limits of their own: `BGPX_RETENTION_DAYS` and
`BGPX_HISTORY_MAX_GB`.

PgBouncer works only in session mode, because the server uses `LISTEN` and
advisory locks.

Then [connect collectors](#collectors).

## Collectors

Routers connect to a collector, and the collector connects to the server. So the
server needs no way into the collector's network. The collector has to reach one
port, 7443, and routes, settings and peers all go over that connection.

1. Run this on any machine with Docker near your routers. The web interface shows it
   under **Collectors**, with the right address and version:

   ```sh
   docker run -d --name bgpx-collector --network host \
     --restart unless-stopped --stop-timeout 30 --ulimit nofile=65536 \
     --read-only --cap-drop ALL --security-opt no-new-privileges \
     -v bgpx-collector:/var/lib/bgpx \
     -e BGPX_SERVER=bgp.example.net:7443 \
     ghcr.io/jvoss/bgpx-collector:0.1.0
   ```

2. Under **Collectors**, it appears as **Waiting for approval**. Choose **Approve** or
   **Deny**. Before you approve it, compare its key with the one in its log, which
   `docker logs bgpx-collector` shows.

If the page shows a wrong address, set `BGPX_SERVER_ADDRESS` on the server.

It starts to work at once. Everything else is set in the web interface, without a file
or a restart. For BGP on port 179, the machine has to allow it to programs without
root:

```sh
echo net.ipv4.ip_unprivileged_port_start=179 | sudo tee /etc/sysctl.d/50-bgpx.conf
sudo sysctl --system
```

How both sides know each other: the collector makes a private key when it starts for
the first time, and keeps it in its volume. When it is approved, it remembers the key
of the server, as SSH does, and from then on talks to no other. If you do not trust
the network in between, compare both keys: the log of the collector shows its own
and that of the server, and the page shows them too. If the log says that the collector
was accepted, but the page does not show it, it talks to somebody else. To rule that
out from the start, set `BGPX_SERVER_KEY`, and the collector takes no other server.

| To | Do |
| --- | --- |
| Give it another name | It asks to be called like its machine. Change that when you approve it, or set `BGPX_COLLECTOR_NAME` |
| Say who may ask | **Who may ask**: from everywhere, from some ranges, or nobody. Collectors that you approved stay connected |
| Cut one off | **Revoke**. It loses the connection within seconds, lets its routers go and forgets its peers. Then all its routes are withdrawn, and the history stays. If somebody may have stolen it, also change the passwords of the BGP and BMP sessions that it had |
| Remove one | **Remove**, for good. A name that a certificate was ever used for stays, revoked, because that certificate would work again |
| Replace the key of the server | **Who may ask**, **Key of this server**. Then start every collector once with the new key in `BGPX_SERVER_KEY` |
| Move one, or set its machine up again | Move the volume, or start with an empty one, and approve it with **Take the place of the collector**, which keeps the settings |
| Upgrade | The server first. Then `docker pull` the new image, `docker rm -f bgpx-collector`, and run the command again with the new version. The volume keeps its key |
| Use Compose or Podman | [deploy/collector](../deploy/collector) has a compose file. Podman takes the same command |

A collector that is on and cannot reach the server keeps its sessions, and changes
wait on its disk. After a restart, it goes on with the settings it had.

With several servers, or in Kubernetes, the address is that of a load balancer which
passes TCP through. It must not end TLS. Any server takes any collector.

### Two collectors for redundancy

Give both the same location and let each router peer with both. Every router's
path counts once, however many collectors report it. If one collector stops,
the other one's data stays, and no alarm says that routes were lost.

### With certificates and a file

Collectors can also have a certificate of a small authority and a configuration file,
for example if a tool manages both.

```sh
bgpx-server pki init pki
bgpx-server pki issue pki server ingest.example.net     # what collectors connect to
bgpx-server pki issue pki fra-1                         # one for each collector ID
```

Give `ca.crt`, `server.crt` and `server.key` to the server in `BGPX_INGEST_CA`,
`BGPX_INGEST_CERT` and `BGPX_INGEST_KEY`, and keep `pki/ca.key` offline. A collector
can only send data under the name in its own certificate. Its file:

```yaml
id: fra-1                 # the name in its certificate
location: Frankfurt       # where the collector itself stands
server:
  address: ingest.example.net:7443
  ca: /etc/bgpx/ca.crt
  cert: /etc/bgpx/fra-1.crt
  key: /etc/bgpx/fra-1.key
spool:
  dir: /var/lib/bgpx
bgp:
  asn: 64500
  router_id: 192.0.2.10
bmp:
  listen: 0.0.0.0:11019
```

`bgpx-collector -check -config collector.yaml` checks a file. Peers can stand in
it, or be managed in the web interface. Both kinds of collectors work side by side.

## Kubernetes

The Helm chart is in [deploy/helm/bgpexplorer](../deploy/helm/bgpexplorer).
[values.yaml](../deploy/helm/bgpexplorer/values.yaml) explains every value.

- `web` answers people and tools, `ingest` takes data from collectors, and `jobs`
  runs detection, monitors and alerts. Web and ingest can have any number of
  replicas. One replica of `jobs` works and the others wait.
- Each entry in `collectors` becomes a StatefulSet with a volume for its spool, a
  configuration and an address for your routers.
- Network policies, disruption budgets, an ingress, autoscaling, and scraping and
  rules for the Prometheus operator.

### Databases

The chart does not install PostgreSQL and ClickHouse, it only takes their addresses.
Use those you have, or an operator such as CloudNativePG. To try it, or for a small
network, [databases.yaml](../deploy/helm/databases.yaml) has one of each, without
backups. Look at the size of the volumes first.

```sh
kubectl create namespace bgpx
pg=$(openssl rand -hex 24) ch=$(openssl rand -hex 24)
kubectl -n bgpx create secret generic bgpx-databases \
  --from-literal=postgres=$pg --from-literal=clickhouse=$ch
kubectl -n bgpx apply -f databases.yaml
```

Either way, the server reads the addresses from a secret. For your own databases,
write their names here:

```sh
kubectl -n bgpx create secret generic bgpx-secrets \
  --from-literal=BGPX_POSTGRES_DSN="postgres://bgpx:$pg@bgpx-postgres/bgpx?sslmode=disable" \
  --from-literal=BGPX_CLICKHOUSE_DSN="clickhouse://bgpx:$ch@bgpx-clickhouse:9000/bgpx" \
  --from-literal=BGPX_SECRET_KEY="$(openssl rand -base64 32)"
```

Keep a copy of `BGPX_SECRET_KEY`, and do not change it: it encrypts what the site
stores. If a tool such as External Secrets writes this secret, restart the server
after a change, for example with Reloader.

### The chart

A small `values.yaml`, with collectors [outside of the cluster](#collectors):

```yaml
publicURL: https://bgp.example.net
secrets: { existingSecret: bgpx-secrets } # BGPX_POSTGRES_DSN, BGPX_CLICKHOUSE_DSN, BGPX_SECRET_KEY
ingress: { enabled: true, className: nginx, host: bgp.example.net }
settings: { BGPX_TRUSTED_PROXIES: 10.0.0.0/8 } # Where the ingress controller runs.
ingest: { service: { type: LoadBalancer } }
networkPolicy: { collectorCIDRs: [198.51.100.0/24] } # Where the collectors are.
```

```sh
helm install bgpexplorer oci://ghcr.io/jvoss/charts/bgpexplorer --version 0.1.0 \
  -n bgpx --create-namespace -f values.yaml
kubectl -n bgpx exec -it deploy/bgpexplorer-web -- /bgpx-server user create ada admin
kubectl -n bgpx get service bgpexplorer-ingest     # shows the address for collectors
```

If you cannot run commands in the containers, leave out the second one. Put
`BGPX_ADMIN_PASSWORD` into the secret before the first start, or use
[single sign-on](ACCESS.md#single-sign-on).

That address, with port 7443, is what collectors need. Set it as
`BGPX_SERVER_ADDRESS`, and the web interface shows it. It is a load balancer for
TCP of its own and not the ingress, which only carries the web interface. No
certificates are needed for it.

### A site that is open to the internet

The network policies of the chart say who may connect to it, but not where it may
connect. [isolation.yaml](../deploy/helm/isolation.yaml) adds that: the databases in
the same namespace, DNS, and HTTPS to the internet, but no private address. So a hole
in the site does not lead into your network. Add the routers that a collector dials.

```sh
kubectl label namespace bgpx pod-security.kubernetes.io/enforce=restricted
kubectl -n bgpx apply -f isolation.yaml
```

### Collectors in the cluster

A name is enough. The collector joins by itself, without an approval, a certificate or
another secret:

```yaml
collectors:
  - { id: fra-1 }
networkPolicy: { routerCIDRs: [192.0.2.0/24] }
```

Then set its AS number under **Collectors**, **Edit**. Or keep it in the values, which
then say what the collector does:

```yaml
  - { id: fra-1, location: Frankfurt, asn: 64500, routerID: 192.0.2.10 }
```

Routers are managed in the web interface either way. **Revoke** cuts off a collector of
the chart too, and it stays cut off. To remove one, take it out of the values first.
A name that was revoked or removed once does not get in by itself again. If you bring
it back, approve it like any other collector.

How it gets in: before it starts, the chart works out a pass for its name from
`BGPX_SECRET_KEY`. The collector and the server prove to each other that they have
it, and the collector never sees the secret key. **Who may ask** does not apply to
passes.

Routers must see the collector under a stable address, and the collector must
see the routers' own addresses. Either use a LoadBalancer with
`externalTrafficPolicy: Local`, which is the default, or `hostNetwork: true` on
dedicated nodes. TTL security and MD5 passwords usually need `hostNetwork`.

`make chart-test` installs the chart in a throwaway cluster, looks up a route, and
approves a collector that runs in Docker outside of it.

## Upgrades

The chart and the images of a release have the same version, and the chart uses
its own version of the images. So leave `image.tag` empty, and there is one number
to change. Renovate can do that:

- **Argo CD** with `repoURL: ghcr.io/jvoss/charts`, `chart: bgpexplorer` and
  `targetRevision: 0.1.0`, or **Flux** with an `OCIRepository` or a
  `HelmRepository` of the type `oci`. Renovate does not look at these files until
  you say where they are:

  ```json
  {
    "argocd": { "managerFilePatterns": ["/^apps/.+\\.ya?ml$/"] },
    "flux": { "managerFilePatterns": ["/^clusters/.+\\.ya?ml$/"] }
  }
  ```
- **A chart of yours** that lists it under `dependencies` with
  `repository: oci://ghcr.io/jvoss/charts`. Renovate finds it by itself.
- **Compose files** in a repository of yours. Renovate finds them by itself. Merge
  the server before collectors on other hosts.

Upgrade the server first, then the collectors. Collectors keep what they receive
on disk meanwhile. `bgpx-server migrate` updates the tables without starting,
for example as a job before a rollout.

## Releasing

For maintainers. Publish a release on GitHub with a tag such as `v1.2.3`, on a
commit of `main` that passed CI and Security. The workflow builds the images and
the chart, puts them into the registry of GitHub, and adds the compose files to
the release. A tag such as `v1.2.3-rc.1`
does not move `latest`. The notes of the release are what Renovate shows people.
In a public repository, `gh attestation verify` proves that an image or chart
came from this workflow:

```sh
gh attestation verify oci://ghcr.io/jvoss/bgpx-server:1.2.3 --repo jvoss/bgpexplorer
```
