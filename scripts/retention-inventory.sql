-- Run with psql -X -f scripts/retention-inventory.sql. See docs/retention-inventory.md.
\set ON_ERROR_STOP on
\set QUIET on
\pset format unaligned
\pset tuples_only on
\if :{?inventory_schema}
\else
\set inventory_schema public
\endif

BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL search_path = pg_catalog;
SET LOCAL timezone = 'UTC';
SET LOCAL datestyle = 'ISO, YMD';
-- Refuse partial counts under a filtering RLS policy. This grants no access.
SET LOCAL row_security = off;

\if :{?as_of}
-- A non-finite clock yields no row. ON_ERROR_STOP makes \gset fail closed.
SELECT :'as_of'::timestamptz AS as_of WHERE isfinite(:'as_of'::timestamptz) \gset
\else
SELECT transaction_timestamp() AS as_of \gset
\endif

-- as_of is a policy clock, not a historical database snapshot.
SELECT jsonb_build_object(
    'kind', 'snapshot', 'schema', :'inventory_schema', 'as_of', :'as_of'::timestamptz,
    'window_start', :'as_of'::timestamptz - interval '24 hours',
    'observed_at', transaction_timestamp(), 'read_only', current_setting('transaction_read_only')::boolean,
    'isolation', current_setting('transaction_isolation'), 'deletion_enabled', false
);

\ir retention/tables.sql
\ir retention/events.sql
\ir retention/jobs.sql

-- Only publish a completed file after psql exits successfully.
SELECT jsonb_build_object('kind', 'complete', 'as_of', :'as_of'::timestamptz) AS trailer \gset
COMMIT;
\echo :trailer
