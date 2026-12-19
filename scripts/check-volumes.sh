#!/usr/bin/env bash
# Exercise the production image with a synthetic journal and two disposable volumes.
# Requires Bash, Python 3, GNU tar and Docker Compose.
set -euo pipefail
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
source_project="mcp-volume-check-${scratch##*.}"
source_project=${source_project,,}
restore_project="$source_project-restore"
export MCP_ENV_FILE="$scratch/check.env"
# Let Docker choose a free loopback port. Health checks run inside the container.
export APP_PORT=0
unset TELEGRAM_DATA_VOLUME
cat > "$MCP_ENV_FILE" <<'ENV'
AUTH_MODE=bearer
PUBLIC_BASE_URL=http://127.0.0.1:8085
TELEGRAM_CHANNEL_ID=-100123456
TELEGRAM_BOT_TOKEN=only-for-the-offline-volume-check
MCP_BEARER_TOKEN=synthetic-test-bearer-key-for-local-ci
ENV

compose() {
  docker compose --env-file "$MCP_ENV_FILE" -f compose.yaml -p "$@"
}
cleanup() {
  compose "$restore_project" down --volumes --rmi local >/dev/null || true
  compose "$source_project" down --volumes --rmi local >/dev/null || true
  rm -rf -- "$scratch"
}
trap cleanup EXIT

compose "$source_project" build bridge
compose "$source_project" create bridge
source_id=$(compose "$source_project" ps --all --quiet bridge)

# Seed the stopped container's volume with a journal made by the first release.
python3 - "$scratch/publications.sqlite3" <<'PY'
import pathlib
import sqlite3
import sys

db = sqlite3.connect(sys.argv[1])
db.executescript(pathlib.Path("internal/sqlitejournal/testdata/publication-journal.sql").read_text())
db.close()
PY
tar --owner=10001 --group=10001 -C "$scratch" -cf - publications.sqlite3 |
  docker run --rm -i --network none --volumes-from "$source_id" golang:1.26.8 tar -xf - -C /data

compose "$source_project" up -d --wait --wait-timeout 90 bridge
compose "$source_project" restart bridge
compose "$source_project" up -d --wait --wait-timeout 90 bridge
compose "$source_project" stop bridge
compose "$source_project" run --rm --no-deps -T bridge admin status legacy:sent > "$scratch/before.json"
docker run --rm --network none --volumes-from "$source_id:ro" golang:1.26.8 tar --exclude=./reader -cf - -C /data . > "$scratch/backup.tar"

docker tag "$source_project-bridge" "$restore_project-bridge"
compose "$restore_project" create --no-build bridge
restore_id=$(compose "$restore_project" ps --all --quiet bridge)
docker run --rm -i --network none --volumes-from "$restore_id" golang:1.26.8 tar -xf - -C /data < "$scratch/backup.tar"
compose "$restore_project" up -d --wait --wait-timeout 90 bridge
compose "$restore_project" stop bridge
compose "$restore_project" run --rm --no-deps -T bridge admin status legacy:sent > "$scratch/after.json"
python3 - "$scratch/before.json" "$scratch/after.json" <<'PY'
import json
import pathlib
import sys

before, after = (json.loads(pathlib.Path(p).read_text()) for p in sys.argv[1:])
assert before == after, (before, after)
assert after["status"] == "published" and after["parts"][0]["message_id"] == 42, after
PY
