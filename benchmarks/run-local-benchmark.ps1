param(
    [string]$BaseUrl = "http://localhost:8080",
    [switch]$TruncateTables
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

docker compose up -d
if ($LASTEXITCODE -ne 0) {
    throw "Failed to start local benchmark stack"
}

$k6 = Get-K6Command

$steps = @(
    @{ Name = "local-smoke"; Command = { & $k6 run -e BASE_URL=$BaseUrl -e SCENARIO=smoke -e BENCHMARK_NAME=local-smoke .\benchmarks\ingest.js } },
    @{ Name = "local-steady"; Command = { & $k6 run -e BASE_URL=$BaseUrl -e SCENARIO=steady -e BENCHMARK_NAME=local-steady .\benchmarks\ingest.js } },
    @{ Name = "local-step"; Command = { & $k6 run -e BASE_URL=$BaseUrl -e SCENARIO=step -e BENCHMARK_NAME=local-step .\benchmarks\ingest.js } },
    @{ Name = "local-peak"; Command = { & $k6 run -e BASE_URL=$BaseUrl -e BENCHMARK_NAME=local-peak .\loadtest-5k.js } },
    @{ Name = "local-e2e"; Command = { powershell -ExecutionPolicy Bypass -File .\benchmarks\e2e-benchmark.ps1 -BaseUrl $BaseUrl -Scenario steady -BenchmarkName local-e2e } },
    @{ Name = "local-scale"; Command = { powershell -ExecutionPolicy Bypass -File .\benchmarks\scaling-efficiency.ps1 -BaseUrl $BaseUrl -Scenario steady -BenchmarkName local-scale } }
)

foreach ($step in $steps) {
    Write-Host "Preparing $($step.Name)..."
    $prepareArgs = @("-ExecutionPolicy", "Bypass", "-File", ".\benchmarks\prepare-local-benchmark.ps1")
    if ($TruncateTables) {
        $prepareArgs += "-TruncateTables"
    }
    & powershell @prepareArgs
    if ($LASTEXITCODE -ne 0) {
        throw "Preparation failed for $($step.Name)"
    }

    Write-Host "Running $($step.Name)..."
    & $step.Command
    if ($LASTEXITCODE -ne 0) {
        throw "Benchmark step failed: $($step.Name)"
    }
}
