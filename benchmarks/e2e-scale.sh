#!/usr/bin/env bash
# End-to-end scalability benchmark (plan 1.12):
#
#	k6 → API → Redis Streams → W workers → PostgreSQL
#
# Runs the short "scale" k6 scenario (~4.5 min) for each requested worker
# count, resetting state between runs, and captures the requested signals:
# events/s (k6), Postgres CPU/mem + deadlocks + WAL rate (pg_stat_database,
# docker stats), transaction/SQL metrics (worker /metrics), Redis lag/pending
# and queue depth (XINFO). Usage:
#
#   ./benchmarks/e2e-scale.sh 1 2 3 4 5     # default
set -euo pipefail
cd "$(dirname "$0")/.."

STACK="docker compose -f benchmarks/docker-compose.bench.yml -p bench --env-file .env"
WORKERS="${@:-1 2 3 4 5}"
STREAM=analytics_stream
SITE=00000000-0000-0000-0000-000000000b02
KEY=bm_local_benchmark_key_2026

pgq() { $STACK exec -T postgres psql -U postgres -d analytics -tAc "$1"; }
rq()  { $STACK exec -T redis redis-cli "$@"; }

snapshot_pg() {
  pgq "SELECT deadlocks||','||xact_commit||','||pg_wal_lsn_diff(pg_current_wal_lsn(),'0/0') FROM pg_stat_database WHERE datname='analytics'"
}
stats_line() {
  docker stats --no-stream --format "{{.Name}} {{.CPUPerc}} {{.MemUsage}}" \
    | grep -E "bench-(postgres|redis|worker)-1" | sort | tr '\n' ' '
  echo
}

echo "=== bringing up benchmark stack (QUEUE=stream) ==="
$STACK up --build -d >/dev/null
sleep 5
./benchmarks/seed-benchmark-site.sh >/dev/null
until curl -s -m 3 http://localhost:8081/health >/dev/null; do sleep 2; done
echo "stack healthy"

for W in $WORKERS; do
  echo ""
  echo "=== workers=$W : resetting state ==="
  # Hard reset: fresh tables, fresh stream+group, exactly W worker replicas.
  pgq "TRUNCATE agg_site_hourly, agg_site_daily, agg_page_daily, agg_source_daily, agg_device_daily, agg_geo_daily, aggregate_work_queue, dead_letter_events, events, raw_events, visitors, sessions, reconciliation_runs RESTART IDENTITY" >/dev/null
  rq DEL $STREAM analytics_queue >/dev/null
  $STACK up -d --scale worker="$W" --force-recreate worker >/dev/null
  sleep 5

  PG_BEFORE=$(snapshot_pg)
  echo "pg before: $PG_BEFORE"

  echo "--- k6 scale scenario, workers=$W ---"
  k6 run -e BASE_URL=http://localhost:8081 -e API_KEY=$KEY -e SITE_ID=$SITE \
    -e SCENARIO=scale -e BENCHMARK_NAME=e2e-w$W benchmarks/ingest.js \
    > benchmarks/results/e2e-w$W-console.log 2>&1 || true

  # Drain: wait for the group to fully catch up (lag and pending at 0).
  for i in $(seq 1 120); do
    LAGNUM=$(rq --raw XINFO GROUPS $STREAM | awk '/^lag$/{getline; print; exit}')
    PENDNUM=$(rq --raw XPENDING $STREAM workers | awk '{print $1}')
    if [ "${LAGNUM:-1}" = "0" ] && [ "${PENDNUM:-1}" = "0" ]; then break; fi
    sleep 5
  done
  sleep 3

  PG_AFTER=$(snapshot_pg)
  EVENTS=$(pgq "SELECT COUNT(*) FROM events")
  DLQ=$(pgq "SELECT COUNT(*) FROM dead_letter_events WHERE status='pending'")
  STATS=$(stats_line)
  WMETRICS=$($STACK exec -T --index 1 worker wget -qO- http://localhost:9091/metrics 2>/dev/null || true)
  TXSUM=$(echo "$WMETRICS" | grep '^transaction_duration_seconds_sum' | awk '{print $2}')
  TXCNT=$(echo "$WMETRICS" | grep '^transaction_duration_seconds_count' | awk '{print $2}')
  SQLCNT=$(echo "$WMETRICS" | grep '^sql_statements_total' | awk '{print $2}')
  RETRIES=$(echo "$WMETRICS" | grep '^retry_total' | awk '{print $2}')
  DEADLOCKS=$(echo "$WMETRICS" | grep '^deadlocks_total' | awk '{print $2}')
  DBERR=$(echo "$WMETRICS" | grep '^db_errors_total' | awk '{print $2}')
  EPS=$(grep -o '"throughput_eps": [0-9.]*' benchmarks/results/e2e-w$W-scale.json | grep -o '[0-9.]*$')
  P95=$(grep -o '"p95": [0-9.]*' benchmarks/results/e2e-w$W-scale.json | head -1 | grep -o '[0-9.]*$')
  ERR=$(grep -o '"error_rate": [0-9.e-]*' benchmarks/results/e2e-w$W-scale.json | grep -o '[0-9.e-]*$')

  echo "RESULT workers=$W eps=$EPS p95=${P95}ms err=$ERR"
  echo "  pg events=$EVENTS dlq_pending=$DLQ"
  echo "  worker1: tx_count=$TXCNT tx_avg_ms=$(awk -v s="$TXSUM" -v c="$TXCNT" 'BEGIN{if(c>0)printf "%.1f", s/c*1000; else print "n/a"}') sql=$SQLCNT retries=$RETRIES deadlocks=$DEADLOCKS db_errors=$DBERR"
  echo "  pg before: $PG_BEFORE"
  echo "  pg after:  $PG_AFTER"
  echo "  containers: $STATS"
done

echo ""
echo "=== done; teardown with: $STACK down -v ==="
