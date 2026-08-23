# Unified Test Runner for Analytics Engine
param(
    [ValidateSet("unit", "integration", "e2e", "parity", "saturation", "all")]
    [string]$Tier = "unit",
    [string]$BaseUrl = "http://localhost:8081"
)

$ErrorActionPreference = "Stop"

Write-Host "=======================================================" -ForegroundColor Cyan
Write-Host " ANALYTICS ENGINE TEST SUITE (Tier: $Tier)" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan

function Run-UnitTests {
    Write-Host "`n[1/4] Running In-Memory Unit Tests..." -ForegroundColor Yellow
    go test -v -count=1 `
        github.com/AgnivaSengupta/analytics-engine/internal/analytics `
        github.com/AgnivaSengupta/analytics-engine/internal/config `
        github.com/AgnivaSengupta/analytics-engine/internal/metrics `
        github.com/AgnivaSengupta/analytics-engine/internal/query `
        github.com/AgnivaSengupta/analytics-engine/internal/queue `
        github.com/AgnivaSengupta/analytics-engine/internal/sketch `
        github.com/AgnivaSengupta/analytics-engine/internal/storage `
        github.com/AgnivaSengupta/analytics-engine/cmd/api `
        github.com/AgnivaSengupta/analytics-engine/cmd/cron
    if ($LASTEXITCODE -ne 0) { throw "Unit tests failed" }
    Write-Host "  -> All unit tests passed!" -ForegroundColor Green
}

function Run-IntegrationTests {
    Write-Host "`n[2/4] Running Database & Stream Integration Tests..." -ForegroundColor Yellow
    go test -v -count=1 `
        github.com/AgnivaSengupta/analytics-engine/internal/storage `
        github.com/AgnivaSengupta/analytics-engine/cmd/worker
    if ($LASTEXITCODE -ne 0) { throw "Integration tests failed" }
    Write-Host "  -> All integration tests passed!" -ForegroundColor Green
}

function Run-ParityTests {
    Write-Host "`n[3/4] Running Historical V1 vs V2 Analytics Parity Test..." -ForegroundColor Yellow
    powershell -ExecutionPolicy Bypass -File .\tests\e2e\test-analytics-parity.ps1
    if ($LASTEXITCODE -ne 0) { throw "Parity tests failed" }
    Write-Host "  -> Analytics parity verified 100%!" -ForegroundColor Green
}

function Run-E2ETests {
    Write-Host "`n[4/4] Running Full E2E Worker Scaling & Crash Redelivery Tests..." -ForegroundColor Yellow
    powershell -ExecutionPolicy Bypass -File .\tests\e2e\run-full-eval.ps1
    if ($LASTEXITCODE -ne 0) { throw "E2E tests failed" }
    Write-Host "  -> Full E2E evaluation passed!" -ForegroundColor Green
}

function Run-SaturationTests {
    Write-Host "`nRunning V2 Saturation Curve Benchmark (2K -> 20K EPS)..." -ForegroundColor Yellow
    powershell -ExecutionPolicy Bypass -File .\tests\e2e\run-saturation-curve.ps1
    if ($LASTEXITCODE -ne 0) { throw "Saturation tests failed" }
    Write-Host "  -> Saturation curve completed!" -ForegroundColor Green
}

switch ($Tier) {
    "unit" {
        Run-UnitTests
    }
    "integration" {
        Run-IntegrationTests
    }
    "parity" {
        Run-ParityTests
    }
    "e2e" {
        Run-E2ETests
    }
    "saturation" {
        Run-SaturationTests
    }
    "all" {
        Run-UnitTests
        Run-IntegrationTests
        Run-ParityTests
        Run-E2ETests
    }
}

Write-Host "`n=======================================================" -ForegroundColor Cyan
Write-Host " TEST RUN COMPLETED SUCCESSFULLY" -ForegroundColor Cyan
Write-Host "=======================================================" -ForegroundColor Cyan
