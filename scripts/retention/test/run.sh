#!/bin/sh
# Only for a disposable PostgreSQL 17 test cluster. The caller supplies libpq
# connection settings. Never seed, reset or drop an existing database.
set -eu
cd "$(dirname "$0")/../../.."
db="retention_test_$$"
createdb -T template0 "$db"
test_sql() {
    psql -X -q -d "$db" -v ON_ERROR_STOP=1 "$@"
}
baseline=internal/data/schema/migrations/0001_baseline.sql
checksum=$(tr -d '\r' < "$baseline" | sha256sum | cut -d ' ' -f 1)
test_sql -1 \
    -c 'SELECT pg_advisory_xact_lock(49464612282)' \
    -c 'CREATE TABLE schema_migrations(name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())' \
    -f "$baseline" \
    -c "INSERT INTO schema_migrations(name,checksum) VALUES ('0001_baseline.sql','$checksum')"
test_sql -f scripts/retention/test/fixture.sql

inventory() {
    test_sql -c 'SET ROLE pg_read_all_data' -c 'SET default_transaction_read_only = on' \
        -c "SET timezone = 'Asia/Singapore'" -v as_of="$1" -f scripts/retention-inventory.sql
}
out=$(mktemp)
trap 'rm -f "$out"' EXIT
if inventory infinity >"$out" 2>/dev/null; then
    echo 'Non-finite inventory clock accepted' >&2
    exit 1
fi
# Validate both snapshots independently. No writes or grants between runs.
for pass in 1 2; do
    inventory 2026-12-12T00:00:00Z >"$out"
    test_sql -c 'CREATE TEMP TABLE result (seq bigint GENERATED ALWAYS AS IDENTITY, doc jsonb)' \
        -c "\copy result(doc) FROM STDIN WITH (FORMAT csv, QUOTE E'\\x01', DELIMITER E'\\x02')" \
        -f scripts/retention/test/check.sql <"$out"
    echo "Retention inventory pass $pass OK"
done

# A filtered read must fail rather than silently presenting a partial inventory.
test_sql -c 'ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY'
if inventory 2026-12-12T00:00:00Z >"$out" 2>&1; then
    echo 'Unexpected success under a filtering policy' >&2
    exit 1
fi
grep -q 'row-level security' "$out"
if grep -q '"kind": "complete"' "$out"; then
    echo 'Printed completion marker for a failed snapshot' >&2
    exit 1
fi
echo 'Retention partial-read guard OK'
