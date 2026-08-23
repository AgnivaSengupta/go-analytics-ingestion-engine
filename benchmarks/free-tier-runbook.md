# Free-Tier Benchmark Runbook

## Goal
Run benchmarks that show both ingestion speed and end-to-end durability on a free or near-free cloud footprint.

## Recommended Layout
- One public API service
- One worker service
- One cron service
- One gRPC read service
- Managed Postgres
- Managed Redis, or a tiny self-hosted Redis container if no free managed tier is available

## Before Each Run
1. Confirm `/health` reports healthy Redis connectivity.
2. Confirm `/metrics` shows queue depth near zero.
3. Clear or isolate previous benchmark data.
4. Warm sleeping services before the measured run.

## Local First Pass
1. `docker compose up --build`
2. `powershell -ExecutionPolicy Bypass -File .\benchmarks\prepare-local-benchmark.ps1 -TruncateTables`
3. `powershell -ExecutionPolicy Bypass -File .\benchmarks\verify-local-db.ps1`
4. In a second terminal, run `powershell -ExecutionPolicy Bypass -File .\benchmarks\capture-local-metrics.ps1 -DurationSeconds 600`
5. Run the local benchmark sequence or `powershell -ExecutionPolicy Bypass -File .\benchmarks\run-local-benchmark.ps1 -TruncateTables`

## Run Order
1. `k6 run -e BASE_URL=<url> -e SCENARIO=smoke -e BENCHMARK_NAME=<name> .\benchmarks\ingest.js`
2. `k6 run -e BASE_URL=<url> -e SCENARIO=steady -e BENCHMARK_NAME=<name> .\benchmarks\ingest.js`
3. `k6 run -e BASE_URL=<url> -e SCENARIO=step -e BENCHMARK_NAME=<name> .\benchmarks\ingest.js`
4. `k6 run -e BASE_URL=<url> -e BENCHMARK_NAME=<name> .\loadtest-5k.js`
5. `k6 run -e GRPC_ADDR=<host:port> -e POST_ID=<post> .\benchmarks\read-under-write.js`
6. `powershell -ExecutionPolicy Bypass -File .\benchmarks\e2e-benchmark.ps1 -BaseUrl <url> -Scenario steady -BenchmarkName <name>`
7. `powershell -ExecutionPolicy Bypass -File .\benchmarks\scaling-efficiency.ps1 -BaseUrl <url> -Scenario steady -BenchmarkName <name>`

## Publish With Each Result
- Request rate and event rate
- p50/p95/p99 latency
- End-to-end latency measured as ingest time plus queue drain-to-baseline time
- Queue depth during and after the run
- Worker drain time after traffic stops
- Insert success/failure counts
- Scaling efficiency across worker replica counts
- Rollup freshness lag
- Any provider throttling or cold-start notes
