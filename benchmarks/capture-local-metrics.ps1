param(
    [string]$BaseUrl = "http://localhost:8080",
    [string]$OutputPath = ".\benchmarks\results\local-host-metrics.jsonl",
    [int]$DurationSeconds = 60,
    [int]$PollIntervalSeconds = 5
)

$end = (Get-Date).AddSeconds($DurationSeconds)

while ((Get-Date) -lt $end) {
    $apiMetrics = Invoke-RestMethod "$BaseUrl/metrics"
    $cpu = (Get-Counter "\Processor(_Total)\% Processor Time").CounterSamples.CookedValue
    $memoryAvailable = (Get-Counter "\Memory\Available MBytes").CounterSamples.CookedValue
    $diskTime = (Get-Counter "\PhysicalDisk(_Total)\% Disk Time").CounterSamples.CookedValue

    [pscustomobject]@{
        timestamp = (Get-Date).ToString("o")
        cpu_percent = [Math]::Round($cpu, 2)
        memory_available_mb = [Math]::Round($memoryAvailable, 2)
        disk_time_percent = [Math]::Round($diskTime, 2)
        redis_queue_depth = $apiMetrics.metrics.redis_queue_depth
        buffer_depth = $apiMetrics.metrics.buffer_depth
        events_dropped_total = $apiMetrics.metrics.counters.events_dropped_total
        redis_events_pushed_total = $apiMetrics.metrics.counters.redis_events_pushed_total
    } | ConvertTo-Json -Depth 5 -Compress | Add-Content $OutputPath

    Start-Sleep -Seconds $PollIntervalSeconds
}
