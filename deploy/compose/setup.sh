#!/bin/sh
# Writes what compose.yaml needs: passwords and a first configuration. It never
# replaces a file, so it can run again:
#
#   ./setup.sh bgp.example.net             # the name that people will type
set -eu
cd "$(dirname "$0")"
umask 077

case "${1:-}" in
"" | -*)
  echo "usage: $0 NAME-OR-ADDRESS-OF-THE-SITE" >&2
  exit 2
  ;;
esac
site=$1
# The containers run as whoever owns these files, but never as root.
uid=$(id -u) gid=$(id -g)
[ "$uid" -ne 0 ] || uid=65532 gid=65532
random() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }
once() { [ -e "$1" ] || cat > "$1"; } # Writes a file from standard input, unless it exists.

mkdir -p config secrets
once .env <<END
SITE=$site
# "internal", or an e-mail address to use Let's Encrypt.
SITE_TLS=internal
BGPX_UID=$uid
BGPX_GID=$gid
END
once config/server.env <<'END'
# Settings of the server, one per line. docs/SETTINGS.md lists them all.
#BGPX_RETENTION_DAYS=90
#BGPX_HISTORY_MAX_GB=500
#BGPX_RPKI_SOURCE=https://console.rpki-client.org/vrps.json
END
for db in postgres clickhouse; do random | once "secrets/${db}_password"; done
random | once secrets/secret_key
once secrets/postgres_dsn <<END
postgres://bgpx:$(cat secrets/postgres_password)@postgres:5432/bgpx?sslmode=disable
END
once secrets/clickhouse_dsn <<END
clickhouse://bgpx:$(cat secrets/clickhouse_password)@clickhouse:9000/bgpx
END
[ "$(id -u)" -ne 0 ] || chown -R "$uid:$gid" config secrets

cat <<END
Ready. Next:
  1. docker compose up -d --wait
  2. docker compose exec server /bgpx-server user create YOURNAME admin
  3. Open https://$site and add a collector under Collectors.
Keep a copy of secrets/ in a safe place.
END

# ClickHouse needs AVX2 on x86 from 26.6 on. Without it, it only says "Illegal
# instruction", and nobody sees that. Virtual machines often hide it.
if [ "$(uname -m)" = x86_64 ] && [ -r /proc/cpuinfo ] && ! grep -qw avx2 /proc/cpuinfo && ! grep -q 'clickhouse-server:25\.' compose.yaml; then
  cat >&2 <<'END'

WARNING: This processor has no AVX2, so ClickHouse will not start. In a virtual
machine, set the processor type to "host" and start the machine again.
END
fi
