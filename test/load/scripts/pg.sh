#!/usr/bin/env bash
# Postgres statistics for load and profiling runs against the e2e stack's Marmot database (container marmot-e2e-db[-$E2E_STACK_NAME]).
#
#   pg.sh explain-on        load auto_explain for new sessions (100 ms, analyze, buffers, no timing, json), turn on log_lock_waits and reconnect Marmot's pool
#   pg.sh analyze           ANALYZE after seeding
#   pg.sh reset             reset pg_stat_statements and the table and index counters (a phase boundary); pg_stat_reset also zeroes n_live_tup, so snapshots carry pg_class.reltuples as est_rows
#   pg.sh snapshot <dir>    write statements, tables, indexes, database and lock statistics as CSV into <dir>
#   pg.sh logs <dir> <since> <until>   save the database log (auto_explain plans, lock waits) for a time window
set -euo pipefail
db="marmot-e2e-db${E2E_STACK_NAME:+-$E2E_STACK_NAME}"
psql() { docker exec -i "$db" psql -X -q -v ON_ERROR_STOP=1 -U marmot -d marmot "$@"; }
# The stack preloads pg_stat_statements but does not create the extension, which its views and reset function need.
ensure() { psql -tAc 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements' >/dev/null 2>&1; }

case "${1:-}" in
  explain-on)
    # session_preload_libraries applies to new connections only, so Marmot's idle pool connections are closed afterwards and pgx opens fresh ones; run this before load, not during it.
    psql <<'SQL'
ALTER SYSTEM SET session_preload_libraries = 'auto_explain';
ALTER SYSTEM SET auto_explain.log_min_duration = '100ms';
ALTER SYSTEM SET auto_explain.log_analyze = on;
ALTER SYSTEM SET auto_explain.log_buffers = on;
ALTER SYSTEM SET auto_explain.log_timing = off;
ALTER SYSTEM SET auto_explain.log_nested_statements = on;
ALTER SYSTEM SET auto_explain.log_format = 'json';
ALTER SYSTEM SET log_lock_waits = on;
SELECT pg_reload_conf();
SQL
    psql -tAc "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = 'marmot' AND pid <> pg_backend_pid() AND backend_type = 'client backend' AND state = 'idle'" >/dev/null
    ;;
  explain-off)
    psql <<'SQL'
ALTER SYSTEM RESET session_preload_libraries;
ALTER SYSTEM RESET log_lock_waits;
SELECT pg_reload_conf();
SQL
    ;;
  analyze)
    psql -c 'ANALYZE'
    ;;
  reset)
    ensure
    psql -tAc 'SELECT pg_stat_statements_reset(); SELECT pg_stat_reset();' >/dev/null
    ;;
  snapshot)
    dir="${2:?snapshot needs a directory}"
    mkdir -p "$dir"
    ensure
    psql -c "\copy (SELECT queryid, calls, round(total_exec_time::numeric, 1) AS total_ms, round(mean_exec_time::numeric, 3) AS mean_ms, round(max_exec_time::numeric, 1) AS max_ms, rows, shared_blks_hit, shared_blks_read, temp_blks_written, round(total_plan_time::numeric, 1) AS plan_ms, left(regexp_replace(query, '\s+', ' ', 'g'), 2000) AS query FROM pg_stat_statements WHERE dbid = (SELECT oid FROM pg_database WHERE datname = 'marmot') ORDER BY total_exec_time DESC LIMIT 300) TO STDOUT WITH CSV HEADER" > "$dir/pg_stat_statements.csv"
    psql -c "\copy (SELECT s.relname, s.seq_scan, s.seq_tup_read, s.idx_scan, s.idx_tup_fetch, s.n_live_tup, c.reltuples::bigint AS est_rows, s.n_dead_tup, s.n_tup_ins, s.n_tup_upd, s.n_tup_hot_upd, s.n_tup_del, pg_total_relation_size(s.relid) AS total_bytes, s.last_autovacuum, s.last_autoanalyze FROM pg_stat_user_tables s JOIN pg_class c ON c.oid = s.relid ORDER BY s.seq_tup_read DESC) TO STDOUT WITH CSV HEADER" > "$dir/pg_stat_user_tables.csv"
    psql -c "\copy (SELECT relname, indexrelname, idx_scan, idx_tup_read, idx_tup_fetch, pg_relation_size(indexrelid) AS index_bytes FROM pg_stat_user_indexes ORDER BY idx_scan ASC, pg_relation_size(indexrelid) DESC) TO STDOUT WITH CSV HEADER" > "$dir/pg_stat_user_indexes.csv"
    psql -c "\copy (SELECT numbackends, xact_commit, xact_rollback, blks_read, blks_hit, tup_returned, tup_fetched, tup_inserted, tup_updated, tup_deleted, temp_files, temp_bytes, deadlocks, round(blk_read_time::numeric, 1) AS blk_read_ms FROM pg_stat_database WHERE datname = 'marmot') TO STDOUT WITH CSV HEADER" > "$dir/pg_stat_database.csv"
    # pg_stat_lock arrived in PostgreSQL 19; on older servers record that it is unavailable.
    if [[ "$(psql -tAc "SELECT to_regclass('pg_catalog.pg_stat_lock') IS NOT NULL")" == "t" ]]; then
      psql -c "\copy (SELECT * FROM pg_stat_lock) TO STDOUT WITH CSV HEADER" > "$dir/pg_stat_lock.csv"
    else
      echo "pg_stat_lock unavailable on $(psql -tAc 'SHOW server_version'); it needs PostgreSQL 19" > "$dir/pg_stat_lock.txt"
    fi
    ;;
  logs)
    dir="${2:?logs needs a directory}"
    mkdir -p "$dir"
    docker logs --since "${3:?since}" --until "${4:?until}" "$db" > "$dir/postgres.log" 2>&1
    grep -c '"Plan"' "$dir/postgres.log" > "$dir/auto_explain_plans.count" || true
    ;;
  *) echo "usage: $0 explain-on|explain-off|analyze|reset|snapshot <dir>|logs <dir> <since> <until>" >&2; exit 2 ;;
esac
