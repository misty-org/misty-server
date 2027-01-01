#!/usr/bin/env bash
# Runs Misty's real background program (misty-agents) against this server and a throwaway PostgreSQL, with a stand-in
# for the agent's own program, so no model runs. The misty and misty-server checkouts lie side by side.
#
#   scripts/test-real-host.sh                 every test
#   scripts/test-real-host.sh -run Restart    some of them; anything here goes to `go test`
#
# Set MISTY_REAL_HOST to use a program that is built already. When it is older than the checkout, set MISTY_MESSAGES to a
# folder with the messages.rs and wire.rs it was built from.
# MISTY_ACTIONS is the list of every tool, actions_generated.json. TestEveryTool fails when one that needs no window of
# Misty's isn't in its tables.
#
# Set MISTY_REAL_CLI to claude, codex or agy to have the real program do the jobs of TestProof. Each is a run on your own
# allowance, with the cheapest model unless MISTY_REAL_CLI_MODEL names another. Nothing else uses it:
#   MISTY_REAL_CLI=claude scripts/test-real-host.sh -v -run TestProof/file
# Set it to mixed for what several agents do together, each a different one. At most 13 runs:
#   MISTY_REAL_CLI=mixed scripts/test-real-host.sh -v -run 'Real(Agents|AgentsCoordinate)$'
# TestLive* runs the app's own code for open Notes and boards, and needs Node and the checkout's node_modules.
#
# Set TEST_DB_HOST, TEST_DB_PORT, TEST_DB_USER, TEST_DB_PASSWORD and TEST_DB_NAME to use a database that has every
# migration already. Without them the script starts one in Docker and removes it at the end.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${MISTY_CHECKOUT:=../misty}"
MISTY_CHECKOUT="$(cd "$MISTY_CHECKOUT" && pwd)"
native="$MISTY_CHECKOUT/desktop/src-tauri"
tmp="$(mktemp -d)"
cleanup() {
  if [ -s "$tmp/postgres.cid" ]; then docker stop "$(cat "$tmp/postgres.cid")" >/dev/null 2>&1 || true; fi
  rm -rf "$tmp"
}
trap cleanup EXIT

if [ -z "${MISTY_REAL_HOST:-}" ]; then
  (cd "$native" && cargo build --locked -p misty-agents --bin misty-agents --message-format=json) >"$tmp/host.jsonl"
  MISTY_REAL_HOST="$(python3 - "$tmp/host.jsonl" <<'PY'
import json, sys
found = ""
for line in open(sys.argv[1]):
    event = json.loads(line)
    if event.get("target", {}).get("name") == "misty-agents" and event.get("executable"):
        found = event["executable"]
print(found)
PY
)"
fi
: "${MISTY_MESSAGES:=$native/crates/misty-core/src/protocol}"
: "${MISTY_ACTIONS:=$native/../../sdk/misty-agent-kit/src/tools/actions_generated.json}"
export MISTY_REAL_HOST MISTY_MESSAGES MISTY_ACTIONS MISTY_CHECKOUT
test -x "$MISTY_REAL_HOST"
test -f "$MISTY_MESSAGES/messages.rs"
test -f "$MISTY_ACTIONS"

if [ -z "${TEST_DB_HOST:-}" ]; then
  export TEST_DB_HOST=127.0.0.1 TEST_DB_USER=misty TEST_DB_NAME=misty_real_test TEST_DB_SSLMODE=disable
  TEST_DB_PASSWORD="$(openssl rand -hex 24)"
  export TEST_DB_PASSWORD
  docker run --rm -d --name "misty-goal-$$" --cidfile "$tmp/postgres.cid" -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data:rw,size=900m \
    -e POSTGRES_USER="$TEST_DB_USER" -e POSTGRES_PASSWORD="$TEST_DB_PASSWORD" -e POSTGRES_DB="$TEST_DB_NAME" \
    pgvector/pgvector:pg16 -c fsync=off >/dev/null
  TEST_DB_PORT="$(docker port "$(cat "$tmp/postgres.cid")" 5432/tcp | head -1 | cut -d: -f2)"
  export TEST_DB_PORT
  database="$(cat "$tmp/postgres.cid")"
  for _ in {1..60}; do
    if docker exec "$database" pg_isready -q -h 127.0.0.1 -U "$TEST_DB_USER" -d "$TEST_DB_NAME"; then break; fi
    sleep 1
  done
  go run github.com/pressly/goose/v3/cmd/goose@v3.26.0 -dir internal/platform/db/migrations postgres \
    "host=$TEST_DB_HOST port=$TEST_DB_PORT user=$TEST_DB_USER password=$TEST_DB_PASSWORD dbname=$TEST_DB_NAME sslmode=disable" up \
    >"$tmp/migrate.log" 2>&1 || { tail -30 "$tmp/migrate.log"; exit 1; }
  PGHOST=$TEST_DB_HOST PGPORT=$TEST_DB_PORT DB_NAME=$TEST_DB_NAME DB_MIGRATION_USER=$TEST_DB_USER \
    DB_MIGRATION_PASSWORD=$TEST_DB_PASSWORD DB_USER=misty_app DB_PASSWORD=misty \
    go run ./cmd/misty-dev-setup grant-app-role >/dev/null
fi

go test ./test/realhost -p 1 -count=1 -timeout "${MISTY_REAL_TIMEOUT:-30m}" "$@"
