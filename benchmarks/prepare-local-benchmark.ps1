param(
    [switch]$TruncateTables,
    [int]$IdleWaitSeconds = 5
)

function Get-Metrics {
    return Invoke-RestMethod "http://localhost:8080/metrics"
}

$user = if ($env:POSTGRES_USER) { $env:POSTGRES_USER } else { "postgres" }
$db = if ($env:POSTGRES_DB) { $env:POSTGRES_DB } else { "analytics" }

Write-Host "Clearing Redis queue..."
docker compose exec -T redis redis-cli DEL analytics_queue
if ($LASTEXITCODE -ne 0) {
    throw "Failed to clear Redis queue"
}

if ($TruncateTables) {
    Write-Host "Truncating analytics tables..."
    docker compose exec -T postgres psql -U $user -d $db -c "TRUNCATE TABLE agg_site_hourly, agg_site_daily, agg_page_daily, agg_source_daily, agg_device_daily, agg_geo_daily, aggregate_work_queue, dead_letter_events, events, raw_events, visitors, sessions, reconciliation_runs, yearly_stats, monthly_stats, daily_stats, hourly_stats, analytics_events RESTART IDENTITY;"
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to truncate analytics tables"
    }
}

Write-Host "Waiting for worker to become idle..."
Start-Sleep -Seconds $IdleWaitSeconds
$metrics = Get-Metrics

[pscustomobject]@{
    queue_depth = $metrics.metrics.redis_queue_depth
    buffer_depth = $metrics.metrics.buffer_depth
    events_dropped_total = $metrics.metrics.counters.events_dropped_total
} | ConvertTo-Json -Depth 4
