# Local Benchmark Report

## Environment
- Benchmark label:
- Device:
- CPU:
- RAM:
- Storage:
- OS:
- Docker Desktop CPU/RAM limits:
- Stack mode: single-host Docker benchmark

## Workload
- Batch size:
- Scenario:
- Worker counts tested:
- DB mode: local Postgres
- Queue mode: local Redis

## Results
| Scenario | Workers | Throughput (RPS) | Throughput (EPS) | p50 ms | p95 ms | p99 ms | Error Rate | Queue Depth After Load | Drain Time s | End-to-End s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Smoke | 1 |  |  |  |  |  |  |  |  |  |
| Steady | 1 |  |  |  |  |  |  |  |  |  |
| Step | 1 |  |  |  |  |  |  |  |  |  |
| Peak | 1 |  |  |  |  |  |  |  |  |  |
| Steady | 3 |  |  |  |  |  |  |  |  |  |
| Steady | 5 |  |  |  |  |  |  |  |  |  |

## Scaling Efficiency
| Workers | Throughput (EPS) | Scaling Efficiency % | Bottleneck |
|---|---:|---:|---|
| 1 |  | 100 |  |
| 3 |  |  |  |
| 5 |  |  |  |

## Host Context
- CPU trend:
- Memory trend:
- Disk active time trend:
- Redis queue trend:
- DB row growth trend:

## Observations
- Highest sustainable steady-state throughput:
- First bottleneck reached:
- Does the queue drain back to baseline:
- Main reason scaling flattened:
- Caveat: results are from a single-host local benchmark, not a multi-VM distributed deployment.
