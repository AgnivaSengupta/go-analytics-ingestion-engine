# V2 Saturation Curve Benchmark Runner with Continuous Metrics Sampling
param(
    [string]$BaseUrl = "http://localhost:8081",
    [string]$SiteID = "00000000-0000-0000-0000-000000000b02",
    [string]$ApiKey = "bm_local_benchmark_key_2026",
    [int]$Workers = 5,
    [int[]]$OfferedEPSList = @(2000, 4000, 6000, 8000, 10000, 12000, 15000, 18000, 20000),
    [string]$StepDuration = "20s"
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
Write-Host " STARTING V2 SATURATION CURVE EXPERIMENT" -ForegroundColor Cyan
Write-Host " (With Continuous Background CPU & Backlog Sampling)" -ForegroundColor Cyan
Write-Host " Stepping from 2K -> 20K Offered EPS (Workers: $Workers)" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan

Write-Host "Ensuring benchmark Docker stack is ready..." -ForegroundColor Yellow
docker compose -f benchmarks/docker-compose.bench.yml -p bench --env-file .env up -d --scale worker=$Workers
Start-Sleep -Seconds 3

# Wait for healthy API
$deadline = (Get-Date).AddSeconds(45)
while ((Get-Date) -lt $deadline) {
    try {
        $res = Invoke-RestMethod "$BaseUrl/health" -TimeoutSec 2
        if ($res.status -eq "ok" -or $res -eq "OK") { break }
    } catch { Start-Sleep -Seconds 2 }
}
Write-Host "Stack is healthy at $BaseUrl" -ForegroundColor Green

# Ensure benchmark site exists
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

$results = @()

foreach ($targetEPS in $OfferedEPSList) {
    $targetRPS = [int]($targetEPS / 10)
    Write-Host "`n--- Testing Offered Load: $targetEPS EPS ($targetRPS req/s, batch 10) ---" -ForegroundColor Yellow

    # Reset tables and queue
    Exec-Pg "TRUNCATE events_v2, sessions_v2, agg2_site_hourly, agg2_site_daily, agg2_pages_hourly, agg2_pages_daily, agg2_sources_hourly, agg2_sources_daily, agg2_geo_hourly, agg2_geo_daily, agg2_devices_hourly, agg2_devices_daily, dead_letter_events, events, raw_events, visitors, sessions RESTART IDENTITY" | Out-Null
    Exec-Redis "DEL analytics_stream analytics_queue" | Out-Null
    Exec-Redis "XGROUP CREATE analytics_stream workers 0-0 MKSTREAM" | Out-Null
    Start-Sleep -Seconds 2

    $pgBefore = Snapshot-Pg
    $walBefore = [int64]$pgBefore.Split(',')[2]
    $deadlocksBefore = [int64]$pgBefore.Split(',')[0]

    $sampleLog = [System.IO.Path]::GetTempFileName()

    # Start background continuous metric sampler (samples CPU & Redis Stream length every 400ms)
    $samplerJob = Start-Job -ScriptBlock {
        param($logFile)
        while ($true) {
            $cpuVal = 0.0
            $backlogVal = 0
            try {
                $stat = docker stats --no-stream --format "{{.Name}} {{.CPUPerc}}" | Select-String "bench-postgres-1"
                if ($stat -and $stat.Line -match "([0-9.]+)%") {
                    $cpuVal = [double]$Matches[1]
                }
            } catch {}

            try {
                $raw = docker compose -f benchmarks/docker-compose.bench.yml -p bench exec -T redis redis-cli XLEN analytics_stream
                if ($raw) { $backlogVal = [int64]$raw.Trim() }
            } catch {}

            Add-Content -Path $logFile -Value "$cpuVal,$backlogVal"
            Start-Sleep -Milliseconds 400
        }
    } -ArgumentList $sampleLog

    $startTime = Get-Date

    # Run k6 load test in foreground
    & k6 run `
        -e BASE_URL=$BaseUrl `
        -e API_KEY=$ApiKey `
        -e SITE_ID=$SiteID `
        -e TARGET_RPS=$targetRPS `
        -e DURATION=$StepDuration `
        -e BATCH_SIZE=10 `
        tests/k6/saturation.js

    $ingestCompletedAt = Get-Date

    # Wait for workers to drain remaining backlog
    for ($i = 0; $i -lt 60; $i++) {
        $pending = (Exec-Redis "XPENDING analytics_stream workers").Trim()
        if ($pending -match "^0\b") { break }
        Start-Sleep -Seconds 1
    }
    $drainedAt = Get-Date

    # Stop continuous sampler
    Stop-Job -Job $samplerJob | Out-Null
    Remove-Job -Job $samplerJob | Out-Null

    $pgAfter = Snapshot-Pg
    $walAfter = [int64]$pgAfter.Split(',')[2]
    $deadlocksAfter = [int64]$pgAfter.Split(',')[0]

    # Parse continuous samples
    $maxCpu = 0.0
    $avgCpu = 0.0
    $peakBacklog = 0
    $cpuSamples = @()

    if (Test-Path $sampleLog) {
        $lines = Get-Content $sampleLog
        foreach ($line in $lines) {
            $parts = $line.Split(',')
            if ($parts.Length -ge 2) {
                $c = [double]$parts[0]
                $b = [int64]$parts[1]
                if ($c -gt $maxCpu) { $maxCpu = $c }
                if ($b -gt $peakBacklog) { $peakBacklog = $b }
                if ($c -gt 0.05) { $cpuSamples += $c }
            }
        }
        Remove-Item $sampleLog -Force -ErrorAction SilentlyContinue
    }
    if ($cpuSamples.Count -gt 0) {
        $avgCpu = [Math]::Round(($cpuSamples | Measure-Object -Average).Average, 1)
    }

    $ingestDurationSec = ($ingestCompletedAt - $startTime).TotalSeconds
    $drainDurationSec = [Math]::Max(0.0, ($drainedAt - $ingestCompletedAt).TotalSeconds)
    $totalDurationSec = ($drainedAt - $startTime).TotalSeconds

    $eventsStored = [int64](Exec-Pg "SELECT COUNT(*) FROM events_v2").Trim()
    $dlqCount = [int64](Exec-Pg "SELECT COUNT(*) FROM dead_letter_events WHERE status='pending'").Trim()
    $deadlockDelta = $deadlocksAfter - $deadlocksBefore
    $walDelta = $walAfter - $walBefore
    $walPerEvent = if ($eventsStored -gt 0) { [Math]::Round($walDelta / $eventsStored, 1) } else { 0 }

    # Extract API metrics from k6 exported summary json
    $p95 = "n/a"
    $offeredActualEPS = 0
    $k6TotalEvents = 0
    $summaryPath = "benchmarks\results\saturation-${targetEPS}eps.json"
    if (Test-Path $summaryPath) {
        $sum = Get-Content $summaryPath | ConvertFrom-Json
        $p95 = "$([Math]::Round($sum.latency_ms.p95, 2)) ms"
        $offeredActualEPS = [Math]::Round($sum.throughput_eps, 1)
        $k6TotalEvents = $sum.http_requests_total * 10
    }

    $lossRate = if ($k6TotalEvents -gt 0) {
        $lost = [Math]::Max(0, $k6TotalEvents - $eventsStored)
        "$([Math]::Round(($lost / $k6TotalEvents) * 100, 2))%"
    } else { "0.00%" }

    $persistedEPS = if ($totalDurationSec -gt 0) { [Math]::Round($eventsStored / $totalDurationSec, 1) } else { 0 }

    $row = [pscustomobject]@{
        OfferedEPS       = $targetEPS
        PersistedEPS     = $persistedEPS
        PeakBacklog      = "$peakBacklog batches"
        DrainSec         = "$([Math]::Round($drainDurationSec, 1))s"
        DbCpuPeak        = "$([Math]::Round($maxCpu, 1))%"
        DbCpuAvg         = "$avgCpu%"
        WalPerEvent      = "$walPerEvent B"
        ApiP95           = $p95
        Deadlocks        = $deadlockDelta
        DLQ              = $dlqCount
        EventsOffered    = $k6TotalEvents
        EventsStored     = $eventsStored
        LossPostDrain    = $lossRate
    }
    $results += $row

    Write-Host "  -> Result: Target=$targetEPS EPS | Persisted=$persistedEPS EPS | Peak Backlog=$peakBacklog batches | Drain=$([Math]::Round($drainDurationSec, 1))s | Peak DB CPU=$([Math]::Round($maxCpu, 1))% | Deadlocks=$deadlockDelta | Loss=$lossRate" -ForegroundColor Green
}

Write-Host "`n=======================================================" -ForegroundColor Cyan
Write-Host " V2 SATURATION CURVE RESULTS (CONTINUOUS SAMPLING)" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan
$results | Format-Table -AutoSize
