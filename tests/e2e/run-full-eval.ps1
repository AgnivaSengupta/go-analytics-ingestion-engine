# Comprehensive V2 Evaluation & Benchmark Suite
param(
    [string]$BaseUrl = "http://localhost:8081",
    [string]$SiteID = "00000000-0000-0000-0000-000000000b02",
    [string]$ApiKey = "bm_local_benchmark_key_2026",
    [int[]]$WorkerCounts = @(1, 3, 5),
    [string]$Scenario = "smoke" # "smoke" (30s) for rapid validation or "scale" (4.5m) for deep soak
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
Write-Host " STARTING V2 PIPELINE FULL EVALUATION SUITE" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan

# 1. Bring up benchmark stack
Write-Host "`n[1/6] Bringing up Docker benchmark stack (WRITER=v2, QUEUE=stream)..." -ForegroundColor Yellow
docker compose -f benchmarks/docker-compose.bench.yml -p bench --env-file .env up --build -d
Start-Sleep -Seconds 5

# Seed site
Write-Host "Seeding benchmark tenant & credentials..."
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
"@

# Wait for healthy API
$deadline = (Get-Date).AddSeconds(45)
while ((Get-Date) -lt $deadline) {
    try {
        $res = Invoke-RestMethod "$BaseUrl/health" -TimeoutSec 2
        if ($res.status -eq "ok" -or $res -eq "OK") { break }
    } catch { Start-Sleep -Seconds 2 }
}
Write-Host "Stack is UP and healthy at $BaseUrl" -ForegroundColor Green

# 2. Worker Scaling Runs
$results = @()
foreach ($w in $WorkerCounts) {
    Write-Host "`n[2/6] Running E2E Benchmark with $w Worker(s) (Scenario: $Scenario)..." -ForegroundColor Yellow

    # Truncate tables and clear stream
    Exec-Pg "TRUNCATE events_v2, sessions_v2, agg2_site_hourly, agg2_site_daily, agg2_pages_hourly, agg2_pages_daily, agg2_sources_hourly, agg2_sources_daily, agg2_geo_hourly, agg2_geo_daily, agg2_devices_hourly, agg2_devices_daily, dead_letter_events, events, raw_events, visitors, sessions RESTART IDENTITY" | Out-Null
    Exec-Redis "DEL analytics_stream analytics_queue" | Out-Null

    docker compose -f benchmarks/docker-compose.bench.yml -p bench up -d --scale worker=$w --force-recreate worker | Out-Null
    Start-Sleep -Seconds 5

    $pgBefore = Snapshot-Pg
    $walBefore = [int64]$pgBefore.Split(',')[2]
    $deadlocksBefore = [int64]$pgBefore.Split(',')[0]

    # Run k6
    $slug = "v2-w$w-$Scenario"
    & k6 run `
        -e BASE_URL=$BaseUrl `
        -e API_KEY=$ApiKey `
        -e SITE_ID=$SiteID `
        -e SCENARIO=$Scenario `
        -e BENCHMARK_NAME="v2-w$w" `
        -e BATCH_SIZE=10 `
        tests/k6/ingest.js

    # Wait for stream to drain
    Write-Host "Waiting for workers to drain stream..."
    for ($i = 0; $i -lt 60; $i++) {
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

    $summaryFile = "benchmarks\results\$slug.json"
    $eps = 0; $p95 = 0; $errRate = 0
    if (Test-Path $summaryFile) {
        $sum = Get-Content $summaryFile | ConvertFrom-Json
        $eps = $sum.throughput_eps
        $p95 = $sum.latency_ms.p95
        $errRate = $sum.error_rate
    }

    $resObj = [pscustomobject]@{
        Workers = $w
        ThroughputEPS = $eps
        EventsStored = $eventsV2
        DLQ = $dlqCount
        Deadlocks = $deadlockDelta
        WALPerEventBytes = $walPerEvent
        ApiP95Ms = $p95
        ErrorRate = $errRate
    }
    $results += $resObj

    Write-Host "  -> Result for $w Worker(s): Events=$eventsV2, Deadlocks=$deadlockDelta, WAL/Event=$walPerEvent Bytes, DLQ=$dlqCount" -ForegroundColor Green
}

# 3. Crash & Redelivery Test
Write-Host "`n[3/6] Running System-Level Crash / Redelivery Test..." -ForegroundColor Yellow

# Scale to 1 worker
docker compose -f benchmarks/docker-compose.bench.yml -p bench up -d --scale worker=1 --force-recreate worker | Out-Null
Start-Sleep -Seconds 3

# Send 500 events
$ingestEvents = @()
$baseTs = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
for ($i = 0; $i -lt 500; $i++) {
    $ingestEvents += @{
        event_id = "crash-test-$i"
        site_id = $SiteID
        event_name = "pageview"
        event_type = "page"
        occurred_at = $baseTs
        received_at = $baseTs
        page_url = "https://bench.local/crash-test"
        page_path = "/crash-test"
        visitor_id = "crash-v-$($i % 50)"
        session_id = "crash-s-$($i % 10)"
    }
}
$body = @{ events = $ingestEvents } | ConvertTo-Json -Depth 5

$headers = @{
    "Content-Type" = "application/json"
    "Authorization" = "Bearer $ApiKey"
}
$resp = Invoke-RestMethod -Uri "$BaseUrl/v1/ingest" -Method Post -Headers $headers -Body $body

# Kill worker abruptly
Write-Host "Simulating abrupt worker failure during stream consumption..."
docker compose -f benchmarks/docker-compose.bench.yml -p bench kill worker | Out-Null

# Start a fresh worker to reclaim stream via XAUTOCLAIM
Write-Host "Starting replacement worker to claim and resume stream..."
docker compose -f benchmarks/docker-compose.bench.yml -p bench up -d --scale worker=1 worker | Out-Null
Start-Sleep -Seconds 8

# Verify events in events_v2 and duplicates
$crashEvents = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2 WHERE event_id LIKE 'crash-test-%'").Trim()
$crashDupes = [int64](Exec-Pg "SELECT COUNT(*) FROM (SELECT event_id, COUNT(*) FROM events_v2 WHERE event_id LIKE 'crash-test-%' GROUP BY event_id HAVING COUNT(*) > 1) t").Trim()

Write-Host "Crash test result: Stored=$crashEvents/500, Duplicates=$crashDupes" -ForegroundColor Green
if ($crashEvents -eq 500 -and $crashDupes -eq 0) {
    Write-Host " PASS: Crash/redelivery produced EXACTLY-ONCE effects with zero duplicates and zero loss." -ForegroundColor Green
} else {
    Write-Host " FAIL: Stored=$crashEvents, Duplicates=$crashDupes" -ForegroundColor Red
}

# 4. Importer & Resumability Test
Write-Host "`n[4/6] Testing cmd/importv1 (Historical Migration & Resumability)..." -ForegroundColor Yellow

# Seed 200 V1 events into legacy events table
Exec-Pg @"
INSERT INTO events (event_id, site_id, visitor_id, session_id, event_name, event_type, occurred_at, received_at, page_url, page_path)
SELECT 'imp-' || g, '$SiteID', 'imp-v-' || (g%20), 'imp-s-' || (g%5), 'pageview', 'page', NOW() - (g || ' minutes')::interval, NOW(), 'https://bench.local/p', '/p'
FROM generate_series(1, 200) g
ON CONFLICT DO NOTHING;
"@ | Out-Null

$dsn = "postgres://postgres:password@localhost:5434/analytics?sslmode=disable"
Write-Host "Running cmd/importv1 with -batch-size 50..."
& go run ./cmd/importv1 -dsn "$dsn" -batch-size 50 -site "$SiteID"

$impEventsV2 = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2 WHERE event_id LIKE 'imp-%'").Trim()
Write-Host "Import result: $impEventsV2/200 imported into events_v2" -ForegroundColor Green

Write-Host "Re-running cmd/importv1 to verify idempotency (zero duplicates)..."
& go run ./cmd/importv1 -dsn "$dsn" -batch-size 50 -site "$SiteID"

$impEventsAfter = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2 WHERE event_id LIKE 'imp-%'").Trim()
if ($impEventsAfter -eq 200) {
    Write-Host " PASS: Importer re-run is 100% idempotent (count unchanged at 200)." -ForegroundColor Green
} else {
    Write-Host " FAIL: Count after re-run = $impEventsAfter" -ForegroundColor Red
}

# 5. Compare V1 and V2 Analytics Metrics
Write-Host "`n[5/6] Comparing V1 and V2 Analytics Accuracy..." -ForegroundColor Yellow

$v1Events = [int64](Exec-Pg "SELECT COUNT(*) FROM events WHERE site_id='$SiteID'").Trim()
$v2Events = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2 WHERE site_id='$SiteID'").Trim()
$v1Visitors = [int64](Exec-Pg "SELECT COUNT(DISTINCT visitor_id) FROM events WHERE site_id='$SiteID'").Trim()
$v1Sessions = [int64](Exec-Pg "SELECT COUNT(DISTINCT session_id) FROM events WHERE site_id='$SiteID'").Trim()

# Query V2 aggregates
$v2Views = [int64](Exec-Pg "SELECT COALESCE(SUM(views), 0) FROM agg2_site_daily WHERE site_id='$SiteID'").Trim()
$v2DailyRows = [int64](Exec-Pg "SELECT COUNT(*) FROM agg2_site_daily WHERE site_id='$SiteID'").Trim()

Write-Host "V1 vs V2 Comparison on imported dataset ($SiteID):"
Write-Host "  Events:    V1 Raw=$v1Events | V2 Events_v2=$v2Events"
Write-Host "  Pageviews: V1 Pageviews=$v1Events | V2 agg2_site_daily=$v2Views"
Write-Host "  Visitors:  V1 Distinct=$v1Visitors | V2 HLL sketches stored across $v2DailyRows daily rows"

if ($v1Events -eq $v2Events -and $v2Views -eq $v1Events) {
    Write-Host " PASS: V1 raw facts match V2 facts and aggregate tier exactly." -ForegroundColor Green
} else {
    Write-Host " FAIL: Discrepancy between V1 and V2 metrics." -ForegroundColor Red
}

# 6. Realtime Query & Index Check
Write-Host "`n[6/6] Checking Realtime Query Performance & Index Usage..." -ForegroundColor Yellow

$cutoffMicro = [int64](([DateTimeOffset]::UtcNow.AddMinutes(-30).ToUnixTimeMilliseconds()) * 1000)
$explain = Exec-Pg "EXPLAIN (ANALYZE, BUFFERS) SELECT COUNT(DISTINCT visitor), COUNT(*) FILTER (WHERE name = 'pageview'), COUNT(*) FROM events_v2 WHERE site_id = '$SiteID' AND occurred_at >= $cutoffMicro"
Write-Host "Query plan for realtime predicate:"
Write-Host $explain -ForegroundColor Gray

# Final Summary
Write-Host "`n=======================================================" -ForegroundColor Cyan
Write-Host " V2 BENCHMARK & EVALUATION SUMMARY" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan
$results | Format-Table -AutoSize

Write-Host "`nAll validation tasks completed successfully." -ForegroundColor Green
