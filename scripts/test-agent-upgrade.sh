#!/usr/bin/env bash
# Compare the same seeded fixture on an archived pre-Library checkout, an
# upgrade of that DB through today's migrations, and a clean installation.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${GOOSE:=.misty/bin/goose}"
base=18fa426d5414664b09c25491e481d0adbfd6110e
fixture=test/contract/postgres
reports="$fixture/testdata/upgrade"
tmp=$(mktemp -d)
container=
cleanup_upgrade_fixture(){
  if [[ -n "$container" ]]; then docker stop "$container" >/dev/null 2>&1 || true; fi
  rm -rf "$tmp"
}
trap cleanup_upgrade_fixture EXIT
mkdir "$tmp/archive"
git archive "$base" | tar -xf - -C "$tmp/archive"
cp "$fixture/upgrade_fixture_test.go" "$tmp/archive/$fixture/"
# The archived API still required a Project for each artifact.
cat >>"$tmp/archive/$fixture/upgrade_fixture_test.go" <<'GO'
func init() {
    prepareUpgradeLibrary = func(t *testing.T, f *artifactsFixture) {
        p, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, projectNamed("Elsewhere"))
        if err != nil { t.Fatal(err) }
        f.project = p.ID
    }
}
GO

unset PGHOSTADDR PGSERVICE PGSERVICEFILE
export PGUSER=misty PGDATABASE=misty_upgrade_test PGHOST=127.0.0.1
PGPASSWORD=$(openssl rand -hex 24)
export PGPASSWORD
container=$(docker run --rm -d -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data:rw,size=900m \
  -e POSTGRES_USER="$PGUSER" -e POSTGRES_PASSWORD="$PGPASSWORD" -e POSTGRES_DB="$PGDATABASE" \
  pgvector/pgvector:pg16 -c fsync=off)
PGPORT=$(docker port "$container" 5432/tcp | cut -d: -f2)
test -n "$PGPORT"
export PGPORT
for _ in {1..45}; do if pg_isready -q; then break; fi; sleep 1; done
pg_isready -q
export DB_HOST="$PGHOST" DB_PORT="$PGPORT" DB_USER="$PGUSER" DB_PASSWORD="$PGPASSWORD" DB_SSLMODE=disable
export TEST_DB_HOST="$PGHOST" TEST_DB_PORT="$PGPORT" TEST_DB_USER="$PGUSER" TEST_DB_PASSWORD="$PGPASSWORD" TEST_DB_SSLMODE=disable
export DB_NAME="$PGDATABASE" TEST_DB_NAME="$PGDATABASE"
migrate_upgrade_schema(){
  "$GOOSE" -dir internal/platform/db/migrations postgres \
    "host=$PGHOST port=$PGPORT user=$PGUSER dbname=$PGDATABASE sslmode=disable" "$@" \
    >"$tmp/migrations.log" 2>&1 || { tail -30 "$tmp/migrations.log"; exit 1; }
}
seed_upgrade_fixture(){
  DB_USER=misty_app DB_PASSWORD="$(openssl rand -hex 22)" DB_MIGRATION_USER="$PGUSER" DB_MIGRATION_PASSWORD="$PGPASSWORD" \
    go run ./cmd/misty-dev-setup grant-app-role
  # Keep these temporary rows until psql has taken its snapshot. The overlay
  # only removes the cleanup reset; the ordinary pre-test reset still runs.
  (cd -P "$1"
   python3 - "$tmp" <<'PYTHON'
import json, pathlib, sys
tmp = pathlib.Path(sys.argv[1])
src = pathlib.Path("test/testkit/postgres.go").resolve()
text = src.read_text()
reset = "t.Cleanup(func() {\n\t\tresetDatabase(t, database)"
if text.count(reset) != 1:
    raise SystemExit("The test database cleanup changed. Recheck this overlay.")
dst = tmp / "postgres.go"
dst.write_text(text.replace(reset, "t.Cleanup(func() {"))
(tmp / "overlay.json").write_text(json.dumps({"Replace": {str(src): str(dst)}}))
PYTHON
   go test -overlay="$tmp/overlay.json" -count=1 "./$fixture" -run '^TestSeedUpgradeFixture$' -v)

}
snapshot_upgrade_fixture(){
  psql -XAt -v ON_ERROR_STOP=1 -f "$reports/$1.sql" >"$tmp/$2"
}

migrate_upgrade_schema up-to 20280906000000
seed_upgrade_fixture "$tmp/archive"
migrate_upgrade_schema up-to 20280911000000
snapshot_upgrade_fixture check-visibility before
for expected in artifacts:3 messages:2 queue:1 devices:2 turns:2; do
  count=$(grep -c "^${expected%:*}|" "$tmp/before" || true)
  if [[ $count -ne ${expected#*:} ]]; then
    echo "Expected $expected, found $count"
    exit 1
  fi
done
test "$(grep -c '^audience|' "$tmp/before")" -gt 8

migrate_upgrade_schema up
snapshot_upgrade_fixture check-visibility after
diff -u "$tmp/before" "$tmp/after"
snapshot_upgrade_fixture normalized upgraded
awk -F '|' '$1=="private" {users++; if($3!=1) exit 1} END {if(users<4) exit 1}' "$tmp/upgraded"
awk -F '|' 'NF>1 {print $1}' "$tmp/after" | sort | uniq -c

psql -X -v ON_ERROR_STOP=1 -c 'CREATE DATABASE misty_fresh_test'
export PGDATABASE=misty_fresh_test DB_NAME=misty_fresh_test TEST_DB_NAME=misty_fresh_test
migrate_upgrade_schema up
seed_upgrade_fixture .
snapshot_upgrade_fixture normalized fresh
diff -u "$tmp/upgraded" "$tmp/fresh"
echo "Upgrade retained identities, audiences, versions, queue, devices and history. Fresh fixture agrees."
