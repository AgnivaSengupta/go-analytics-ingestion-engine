param(
    [string]$BaseUrl = "http://localhost:8080",
    [string]$Scenario = "steady",
    [string]$BenchmarkName = "scale",
    [int]$BatchSize = 10,
    [int]$PostCount = 25,
    [int[]]$WorkerCounts = @(1, 3, 5),
    [int]$WarmupSeconds = 10,
    [switch]$TruncateTables
)

$resultDir = Join-Path "benchmarks\results" ""
$reports = @()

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

foreach ($workerCount in $WorkerCounts) {
    Write-Host "Running benchmark with $workerCount worker(s)..."
    & docker compose up -d --scale worker=$workerCount
    if ($LASTEXITCODE -ne 0) {
        throw "docker compose failed while scaling to $workerCount workers"
    }

    Wait-ForApi -Url $BaseUrl
    Start-Sleep -Seconds $WarmupSeconds

    $prepareArgs = @("-ExecutionPolicy", "Bypass", "-File", ".\benchmarks\prepare-local-benchmark.ps1")
    if ($TruncateTables) {
        $prepareArgs += "-TruncateTables"
    }
    & powershell.exe @prepareArgs
    if ($LASTEXITCODE -ne 0) {
        throw "Preparation failed for $workerCount workers"
    }

    $runName = "$BenchmarkName-w$workerCount"
    & powershell.exe -ExecutionPolicy Bypass -File ".\benchmarks\e2e-benchmark.ps1" `
        -BaseUrl $BaseUrl `
        -Scenario $Scenario `
        -BenchmarkName $runName `
        -BatchSize $BatchSize `
        -PostCount $PostCount

    if ($LASTEXITCODE -ne 0) {
        throw "end-to-end benchmark failed for $workerCount workers"
    }

    $reportPath = Join-Path $resultDir "$runName-$Scenario-e2e.json"
    $report = Get-Content $reportPath | ConvertFrom-Json
    $report | Add-Member -NotePropertyName worker_count -NotePropertyValue $workerCount
    $reports += $report
}

$baseline = $reports | Where-Object { $_.worker_count -eq 1 } | Select-Object -First 1
if (-not $baseline) {
    throw "Scaling efficiency requires a 1-worker baseline run"
}

$summary = foreach ($report in $reports) {
    $efficiency = 0
    if ($baseline.throughput_eps -gt 0) {
        $efficiency = ($report.throughput_eps / ($baseline.throughput_eps * $report.worker_count)) * 100
    }

    [pscustomobject]@{
        worker_count = $report.worker_count
        throughput_rps = $report.throughput_rps
        throughput_eps = $report.throughput_eps
        error_rate = $report.error_rate
        p95_latency_ms = $report.latency_ms.p95
        end_to_end_seconds = $report.end_to_end.total_end_to_end_seconds
        scaling_efficiency_percent = [Math]::Round($efficiency, 2)
    }
}

$summary | ConvertTo-Json -Depth 5 | Set-Content (Join-Path $resultDir "$BenchmarkName-scaling.json")

$lines = @("# Scaling Efficiency Summary", "")
foreach ($row in $summary) {
    $lines += "- Workers: $($row.worker_count)"
    $lines += "- Throughput (EPS): $($row.throughput_eps)"
    $lines += "- p95 latency: $($row.p95_latency_ms) ms"
    $lines += "- End-to-end latency: $($row.end_to_end_seconds) s"
    $lines += "- Scaling efficiency: $($row.scaling_efficiency_percent)%"
    $lines += ""
}
$lines | Set-Content (Join-Path $resultDir "$BenchmarkName-scaling.md")

$summary | Format-Table -AutoSize
