# V2 Benchmark: Maximum Ceiling Stress Test
param(
    [string]$BaseUrl = "http://localhost:8081",
    [string]$SiteID = "00000000-0000-0000-0000-000000000b02",
    [string]$ApiKey = "bm_local_benchmark_key_2026",
    [int]$Workers = 5
)

$ErrorActionPreference = "Stop"

function Exec-Pg([string]$Sql) {
    docker compose -f benchmarks/docker-compose.bench.yml -p bench exec -T postgres `
        psql -U postgres -d analytics -tAc "$Sql"
}

function Exec-Redis([string]$Cmd) {
    docker compose -f benchmarks/docker-compose.bench.yml -p bench exec -T redis `
        redis-cli $Cmd.Split(' ')
}

function Snapshot-Pg() {
    $raw = Exec-Pg "SELECT deadlocks||','||xact_commit||','||pg_wal_lsn_diff(pg_current_wal_lsn(),'0/0') FROM pg_stat_database WHERE datname='analytics'"
    return $raw.Trim()
}

Write-Host "=======================================================" -ForegroundColor Cyan
Write-Host " STARTING V2 MAXIMUM CEILING STRESS BENCHMARK" -ForegroundColor Cyan
Write-Host " Testing up to 15k-18k Offered EPS (Workers: $Workers)" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan

# 1. Reset tables and queue
Write-Host "`nResetting database tables & Redis Stream..." -ForegroundColor Yellow
Exec-Pg "TRUNCATE events_v2, sessions_v2, agg2_site_hourly, agg2_site_daily, agg2_pages_hourly, agg2_pages_daily, agg2_sources_hourly, agg2_sources_daily, agg2_geo_hourly, agg2_geo_daily, agg2_devices_hourly, agg2_devices_daily, dead_letter_events, events, raw_events, visitors, sessions RESTART IDENTITY" | Out-Null
Exec-Redis "DEL analytics_stream analytics_queue" | Out-Null

# 2. Scale workers
docker compose -f benchmarks/docker-compose.bench.yml -p bench up -d --scale worker=$Workers --force-recreate worker | Out-Null
Start-Sleep -Seconds 5

# Ensure benchmark tenant exists
$keyHash = [BitConverter]::ToString([System.Security.Cryptography.SHA256]::Create().ComputeHash([System.Text.Encoding]::UTF8.GetBytes($ApiKey))).Replace("-","").ToLower()
Exec-Pg @"
INSERT INTO users (id, name, email, password_hash)
VALUES ('00000000-0000-0000-0000-000000000b01', 'benchmark', 'benchmark@bench.local', 'not-a-real-hash')
ON CONFLICT (email) DO NOTHING;

INSERT INTO sites (id, name, url, user_id)
VALUES ('$SiteID', 'benchmark', 'https://bench.local', '00000000-0000-0000-0000-000000000b01')
ON CONFLICT (id) DO NOTHING;

INSERT INTO api_keys (id, name, site_id, user_id, key_hash, key_type)
VALUES ('00000000-0000-0000-0000-000000000b03', 'benchmark', '$SiteID', '00000000-0000-0000-0000-000000000b01', '$keyHash', 'public')
ON CONFLICT (key_hash) DO NOTHING;
"@ | Out-Null

$pgBefore = Snapshot-Pg
$walBefore = [int64]$pgBefore.Split(',')[2]
$deadlocksBefore = [int64]$pgBefore.Split(',')[0]

# 3. Execute Step Ramping Scenario (to 15,000 EPS peak)
Write-Host "`n[1/2] Running Ramping Step Scenario (up to 1,500 req/s = 15,000 EPS)..." -ForegroundColor Yellow
& k6 run `
    -e BASE_URL=$BaseUrl `
    -e API_KEY=$ApiKey `
    -e SITE_ID=$SiteID `
    -e SCENARIO=step `
    -e BENCHMARK_NAME="v2-ceiling-step" `
    -e BATCH_SIZE=10 `
    tests/k6/ingest.js

# 4. Execute Spike Scenario (burst to 1,800 req/s = 18,000 EPS peak)
Write-Host "`n[2/2] Running Spike Burst Scenario (burst to 1,800 req/s = 18,000 EPS)..." -ForegroundColor Yellow
& k6 run `
    -e BASE_URL=$BaseUrl `
    -e API_KEY=$ApiKey `
    -e SITE_ID=$SiteID `
    -e SCENARIO=spike `
    -e BENCHMARK_NAME="v2-ceiling-spike" `
    -e BATCH_SIZE=10 `
    tests/k6/ingest.js

# 5. Wait for full queue drain
Write-Host "`nWaiting for workers to drain high-volume backlog..." -ForegroundColor Yellow
for ($i = 0; $i -lt 120; $i++) {
    $pending = (Exec-Redis "XPENDING analytics_stream workers").Trim()
    if ($pending -match "^0\b") { break }
    Start-Sleep -Seconds 2
}

$pgAfter = Snapshot-Pg
$walAfter = [int64]$pgAfter.Split(',')[2]
$deadlocksAfter = [int64]$pgAfter.Split(',')[0]

$eventsV2 = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2").Trim()
$dlqCount = [int64](Exec-Pg "SELECT COUNT(*) FROM dead_letter_events WHERE status='pending'").Trim()
$deadlockDelta = $deadlocksAfter - $deadlocksBefore
$walDelta = $walAfter - $walBefore
$walPerEvent = if ($eventsV2 -gt 0) { [Math]::Round($walDelta / $eventsV2, 1) } else { 0 }

Write-Host "`n=======================================================" -ForegroundColor Cyan
Write-Host " V2 CEILING BENCHMARK RESULTS" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan
Write-Host "Total Events Persisted in events_v2: $eventsV2" -ForegroundColor Green
Write-Host "Deadlocks Observed:                 $deadlockDelta" -ForegroundColor Green
Write-Host "Dead Letter Queue (DLQ):            $dlqCount" -ForegroundColor Green
Write-Host "WAL per Event:                      $walPerEvent Bytes" -ForegroundColor Green
Write-Host "=======================================================" -ForegroundColor Cyan
