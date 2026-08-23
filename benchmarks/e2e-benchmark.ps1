param(
    [string]$BaseUrl = "http://localhost:8080",
    [string]$Scenario = "steady",
    [string]$BenchmarkName = "local",
    [int]$BatchSize = 10,
    [int]$PostCount = 25,
    [string]$ScriptPath = ".\benchmarks\ingest.js",
    [int]$PollIntervalSeconds = 5,
    [int]$DrainTimeoutMinutes = 30
)

function Get-K6Command {
    $command = Get-Command k6 -ErrorAction SilentlyContinue
    if ($command) {
        return $command.Source
    }

    $defaultPath = "C:\Program Files\k6\k6.exe"
    if (Test-Path $defaultPath) {
        return $defaultPath
    }

    throw "k6 executable not found. Install k6 or add it to PATH."
}

function Wait-ForApi {
    param(
        [string]$Url,
        [int]$TimeoutSeconds = 60
    )

    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        try {
            $health = Invoke-RestMethod "$Url/health"
            if ($health.status -eq "ok" -or $health -eq "OK") {
                return
            }
        } catch {
        }

        Start-Sleep -Seconds 2
    }

    throw "API did not become healthy within $TimeoutSeconds seconds"
}

function Get-BenchmarkMetrics {
    param([string]$Url)
    return Invoke-RestMethod "$Url/metrics"
}

function Get-QueueDepth {
    param([string]$Url)
    $metrics = Get-BenchmarkMetrics -Url $Url
    return [int64]$metrics.metrics.redis_queue_depth
}

$resultDir = Join-Path "benchmarks\results" ""
$slug = "$BenchmarkName-$Scenario"
Wait-ForApi -Url $BaseUrl
$baselineDepth = Get-QueueDepth -Url $BaseUrl
$startedAt = Get-Date
$k6 = Get-K6Command

& $k6 run `
    --summary-export "$resultDir$slug.raw.json" `
    -e BASE_URL=$BaseUrl `
    -e SCENARIO=$Scenario `
    -e BENCHMARK_NAME=$BenchmarkName `
    -e BATCH_SIZE=$BatchSize `
    -e POST_COUNT=$PostCount `
    $ScriptPath

if ($LASTEXITCODE -ne 0) {
    throw "k6 run failed with exit code $LASTEXITCODE"
}

$ingestCompletedAt = Get-Date
$queueDepthAfterLoad = Get-QueueDepth -Url $BaseUrl
$drainDeadline = $ingestCompletedAt.AddMinutes($DrainTimeoutMinutes)
$currentDepth = $queueDepthAfterLoad

while ((Get-Date) -lt $drainDeadline) {
    if ($currentDepth -le $baselineDepth) {
        break
    }

    Start-Sleep -Seconds $PollIntervalSeconds
    $currentDepth = Get-QueueDepth -Url $BaseUrl
}

$drainedAt = Get-Date
$summaryPath = Join-Path $resultDir "$slug.json"
$summary = Get-Content $summaryPath | ConvertFrom-Json

$report = [pscustomobject]@{
    benchmark = $summary.benchmark
    throughput_rps = $summary.throughput_rps
    throughput_eps = $summary.throughput_eps
    http_requests_total = $summary.http_requests_total
    error_rate = $summary.error_rate
    latency_ms = $summary.latency_ms
    end_to_end = [pscustomobject]@{
        queue_depth_before = $baselineDepth
        queue_depth_after_load = $queueDepthAfterLoad
        queue_depth_after_drain = $currentDepth
        ingest_duration_seconds = [Math]::Round(($ingestCompletedAt - $startedAt).TotalSeconds, 3)
        drain_duration_seconds = [Math]::Round(($drainedAt - $ingestCompletedAt).TotalSeconds, 3)
        total_end_to_end_seconds = [Math]::Round(($drainedAt - $startedAt).TotalSeconds, 3)
        drained_to_baseline = ($currentDepth -le $baselineDepth)
    }
}

$report | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $resultDir "$slug-e2e.json")
@"
# End-to-End Benchmark Summary

- Scenario: $Scenario
- Base URL: $BaseUrl
- Throughput (RPS): $($report.throughput_rps)
- Throughput (EPS): $($report.throughput_eps)
- Error rate: $($report.error_rate)
- Request latency p50: $($report.latency_ms.p50) ms
- Request latency p95: $($report.latency_ms.p95) ms
- Request latency p99: $($report.latency_ms.p99) ms
- Queue depth before run: $baselineDepth
- Queue depth after load: $queueDepthAfterLoad
- Queue depth after drain: $currentDepth
- Ingest duration: $($report.end_to_end.ingest_duration_seconds) s
- Drain duration: $($report.end_to_end.drain_duration_seconds) s
- End-to-end latency: $($report.end_to_end.total_end_to_end_seconds) s
- Drained to baseline: $($report.end_to_end.drained_to_baseline)
"@ | Set-Content (Join-Path $resultDir "$slug-e2e.md")

$report | ConvertTo-Json -Depth 6
