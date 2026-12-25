#!/bin/sh
# Writes what compose.yaml needs: passwords, certificates and a first
# configuration. It never replaces a file, so it can run again, for example to add
# a collector:
#
#   ./setup.sh bgp.example.net             # the name that people will type
#   ./setup.sh collector fra-1             # certificate for a collector elsewhere
set -eu
cd "$(dirname "$0")"
umask 077

image=$(sed -n 's/^ *image: *\([^ ]*bgpx-server[^ ]*\).*/\1/p' compose.yaml)
# The containers run as whoever owns these files, but never as root.
uid=$(id -u) gid=$(id -g)
[ "$uid" -ne 0 ] || uid=65532 gid=65532

own() { [ "$(id -u)" -ne 0 ] || chown -R "$uid:$gid" "$@"; }
pki() { docker run --rm --network none --user "$uid:$gid" -v "$PWD/pki:/pki" "$image" pki "$@"; }
random() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }
once() { [ -e "$1" ] || cat > "$1"; } # Writes a file from standard input, unless it exists.
issue() { # name, addresses...
  [ -e "pki/$1/$1.key" ] && return
  pki issue /pki "$@"
  mkdir -p "pki/$1"
  mv "pki/$1.crt" "pki/$1.key" "pki/$1/"
  cp pki/ca.crt "pki/$1/"
}

case "${1:-}" in
"" | -*)
  echo "usage: $0 NAME-OR-ADDRESS-OF-THE-SITE | $0 collector ID" >&2
  exit 2
  ;;
collector)
  [ -n "${2:-}" ] && [ -e pki/ca.key ] || { echo "Name the collector, after ./setup.sh for the site itself." >&2; exit 2; }
  issue "$2"
  echo "Copy pki/$2 to the collector's host. docs/INSTALL.md shows its configuration."
  exit
  ;;
esac
site=$1

mkdir -p config pki secrets spool
own config pki secrets spool
once .env <<END
SITE=$site
# "internal", or an e-mail address to use Let's Encrypt.
SITE_TLS=internal
BGPX_UID=$uid
BGPX_GID=$gid
COMPOSE_PROFILES=collector
END
once config/server.env <<'END'
# Settings of the server, one per line. docs/SETTINGS.md lists them all.
#BGPX_RETENTION_DAYS=90
#BGPX_HISTORY_MAX_GB=500
#BGPX_RPKI_SOURCE=https://console.rpki-client.org/vrps.json
END
once config/collector.yaml <<'END'
# Routers can stand here, or be added in the web interface under Peering.
id: local
server:
  address: 127.0.0.1:7443
  ca: /etc/bgpx/pki/ca.crt
  cert: /etc/bgpx/pki/local.crt
  key: /etc/bgpx/pki/local.key
spool:
  dir: /var/lib/bgpx
bgp:
  asn: 64500            # Yours.
  router_id: 192.0.2.10 # The address of this machine.
bmp:
  listen: 0.0.0.0:11019
END
for db in postgres clickhouse; do random | once "secrets/${db}_password"; done
random | once secrets/secret_key
once secrets/postgres_dsn <<END
postgres://bgpx:$(cat secrets/postgres_password)@postgres:5432/bgpx?sslmode=disable
END
once secrets/clickhouse_dsn <<END
clickhouse://bgpx:$(cat secrets/clickhouse_password)@clickhouse:9000/bgpx
END
[ -e pki/ca.key ] || pki init /pki
issue server "$site" localhost 127.0.0.1
issue local
own config pki secrets spool

cat <<END
Ready. Next:
  1. Put your AS number and the address of this machine into config/collector.yaml.
  2. Let programs without root use port 179, for BGP:
       echo net.ipv4.ip_unprivileged_port_start=179 | sudo tee /etc/sysctl.d/50-bgpx.conf
       sudo sysctl --system
  3. docker compose up -d --wait
  4. docker compose exec server /bgpx-server user create YOURNAME admin
Then open https://$site
Keep a copy of secrets/ and pki/ in a safe place.
END
