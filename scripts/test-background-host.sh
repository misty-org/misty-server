#!/usr/bin/env bash
# Run from any directory with the misty and misty-server checkouts side by side.
# The only provider binaries visible to the offline host fixture are test scripts.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${MISTY_CHECKOUT:=../misty}"
: "${GOOSE:=.misty/bin/goose}"
tmp="$(mktemp -d)"
name="misty-background-test-$$"
cleanup(){
  if [ -s "$tmp/postgres.cid" ]; then
    docker stop "$(cat "$tmp/postgres.cid")" >/dev/null 2>&1 || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT
# Browser mode supplies only native shell stand-ins. Build into the fixture
# directory unless the caller requested existing production bundles.
if [ "${MISTY_QA_WEB:-}" = 1 ]; then
  if [ -z "${MISTY_QA_BUNDLES:-}" ]; then
    export MISTY_QA_BUNDLES="$tmp/bundles"
    (
      cd "$MISTY_CHECKOUT"
      export VITE_MISTY_MESSAGES=1 VITE_MISTY_PERSONAL_LIBRARY=1 VITE_MISTY_LIBRARY_LINKS=1
      export VITE_MISTY_SOCIAL=1 VITE_MISTY_AGENT_MENTIONS=1 VITE_MISTY_AGENT_INSTALLATIONS=1
      unset TAURI_ENV_PLATFORM
      for mode in mobile desktop; do
        node_modules/.bin/vite build --mode "$mode" --config .config/vite.config.ts \
          --outDir "$MISTY_QA_BUNDLES/$mode" --logLevel error
      done
    )
  fi
  for mode in mobile desktop; do
    test -f "$MISTY_QA_BUNDLES/$mode/index.html" || { echo "Missing $mode bundle" >&2; exit 1; }
  done
fi
(
  cd "$MISTY_CHECKOUT/src-tauri"
  cargo test --locked --offline --lib -p host --no-run --message-format=json
) > "$tmp/build.jsonl"
MISTY_TEST_HOST_BIN=$(python3 - "$tmp/build.jsonl" <<'PY'
import json,sys
for line in open(sys.argv[1]):
    event = json.loads(line)
    if event.get("target",{}).get("name")=="host" and event.get("executable"):
        print(event["executable"])
PY
)
test -x "$MISTY_TEST_HOST_BIN"
export MISTY_TEST_HOST_BIN
export PGUSER=misty PGDATABASE=misty_test PGHOST=127.0.0.1
pull=missing
if [ "${MISTY_QA_PAIRED:-}" = 1 ]; then
  pull=never
  export PGDATABASE="misty_paired_$(openssl rand -hex 8)_test"
fi
PGPASSWORD="$(openssl rand -hex 24)"
export PGPASSWORD
docker run --pull="$pull" --rm -d --cidfile "$tmp/postgres.cid" --name "$name" -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data:rw,size=900m \
  -e POSTGRES_USER="$PGUSER" -e POSTGRES_PASSWORD="$PGPASSWORD" -e POSTGRES_DB="$PGDATABASE" \
  pgvector/pgvector:pg16 -c fsync=off >/dev/null
PGPORT="$(docker port "$name" 5432/tcp | cut -d: -f2)"
test -n "$PGPORT"
export PGPORT
for _ in {1..45}; do if pg_isready -q; then break; fi; sleep 1; done
pg_isready -q
export DB_HOST="$PGHOST" DB_PORT="$PGPORT" DB_USER="$PGUSER" DB_NAME="$PGDATABASE" DB_PASSWORD="$PGPASSWORD" DB_SSLMODE=disable
export TEST_DB_HOST="$PGHOST" TEST_DB_PORT="$PGPORT" TEST_DB_USER="$PGUSER" TEST_DB_NAME="$PGDATABASE" TEST_DB_PASSWORD="$PGPASSWORD" TEST_DB_SSLMODE=disable
"$GOOSE" -dir internal/platform/db/migrations postgres "host=$PGHOST port=$PGPORT user=$PGUSER dbname=$PGDATABASE sslmode=disable" up > "$tmp/migrate.log" 2>&1 || { tail -30 "$tmp/migrate.log"; exit 1; }
DB_PASSWORD="$(openssl rand -hex 22)"
export DB_USER=misty_app DB_PASSWORD
DB_MIGRATION_USER="$PGUSER" DB_MIGRATION_PASSWORD="$PGPASSWORD" go run ./cmd/misty-dev-setup grant-app-role
if [ "${MISTY_QA_PAIRED:-}" = 1 ]; then
  go test -p 1 -count=1 -timeout 90s -v -run '^TestPairedHerdrThroughPostgres$' ./internal/platform/httpapi
  exit
fi
if [ "${MISTY_QA_WEB:-}" = 1 ]; then
  export MISTY_CHECKOUT="$(cd "$MISTY_CHECKOUT" && pwd)"
  go test -p 1 -count=1 -timeout 4m -v -run '^TestBrowserHostContract$' ./internal/platform/httpapi
  exit
fi
if [ "${MISTY_QA_SIMULATOR:-}" = 1 ]; then
  go test -p 1 -count=1 -timeout 11m -v -run '^TestSimulatorHostContract$' ./internal/platform/httpapi
  exit
fi
go test -p 1 -count=1 -timeout 90s -v -run '^TestBackgroundHostContract$' ./internal/platform/httpapi
