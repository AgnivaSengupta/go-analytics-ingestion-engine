# Analytics Engine

Self-hosted web analytics in one Go binary. Events go to an embedded **DuckDB** file, while users, sites and keys go to an embedded **SQLite** file. You don't need to run Redis, Postgres or cron. A Next.js dashboard comes with it.

```
tracker.js ─POST /v1/ingest─► handler ─► ring buffer ─(1s or 10k rows)─► flusher ─1 tx─► events.duckdb
dashboard ─cookie─► /v1/sites/... ─ ownership check (meta.sqlite) ─ SQL over raw events ─┘
```

- **Ingest:** the handler validates and enriches each event (UA, referrer, UTM, GeoIP), then pushes the batch into a fixed-size, preallocated ring buffer. A batch is accepted completely or not at all. If the buffer is full, the client gets `503` with `Retry-After`.
- **Write:** a single flusher goroutine is the only DuckDB writer. It writes each batch with the Appender inside one transaction, so a failed write leaves no partial rows and a retry never duplicates them.
- **Read:** every stat is computed from raw events when you query it: visitors, sessions, bounce rate, duration, entry pages and sources. The numbers are exact however events were split across batches, with no rollup tables to drift.
- **Shutdown:** on SIGINT/SIGTERM the server stops accepting requests, drains the buffer and checkpoints. If the process is killed with `kill -9`, up to ~1s of buffered events can be lost.
- **Scale:** it runs as one process and you scale it up, not out. DuckDB locks its file, so a second server on the same data directory refuses to start. The target is ~10k events/s on a 4-core box.

## Quick start

```sh
cp .env.example .env    # optional
docker compose up -d --build
```

Open http://localhost:3000, register, and add a site. The dialog shows the snippet to paste into your pages:

```html
<script src="http://localhost:3000/tracker.js"></script>
<script>
  new AnalyticsEngine({ siteId: "…", apiKey: "…", endpoint: "http://localhost:3000/v1/ingest" }).trackPageView();
</script>
```

The dashboard proxies `/v1/*` and `/tracker.js` to the engine, which keeps the login cookie first-party. Trackers can also post straight to the engine on `:8080`. Set `NEXT_PUBLIC_ANALYTICS_URL` at dashboard build time to put that origin into the snippet.

Data lives in the `analytics_data` volume: `events.duckdb` and `meta.sqlite`.

## Configuration

Settings are read from flags first, then environment variables, then a `-config` KEY=VALUE file, then defaults.

| Variable | Default | |
|---|---|---|
| `DATA_DIR` | `data` | Holds both database files |
| `LISTEN_ADDR` | `:8080` | |
| `RETENTION_DAYS` | `0` (keep forever) | Old events are deleted hourly |
| `BUFFER_SIZE` | `65536` | Ring buffer capacity in events, rounded up to a power of two |
| `GEOIP_DB_PATH` | | GeoLite2 Country/City `.mmdb`. Without it, countries show as Unknown |
| `SECURE_COOKIES` | `false` | Set to `true` when the dashboard is served over HTTPS |
| `PROXY_HEADER` | | e.g. `X-Forwarded-For`. Set it **only** when a trusted proxy sits in front, otherwise clients can spoof their IP |

## Backup

```sh
docker compose stop analytics
docker compose run --rm analytics backup /data/backup-$(date +%F)
docker compose start analytics
```

This writes `meta.sqlite` (via `VACUUM INTO`) and `events/` (via DuckDB `EXPORT DATABASE`, as Parquet). DuckDB allows one process per file, so stop the server first.

## Development

DuckDB's Go driver uses cgo, so you need Go 1.26 and a C toolchain:

```sh
CGO_ENABLED=1 go test -race ./...
go run ./cmd/analytics serve
cd dashboard && npm ci --legacy-peer-deps && npm run dev
```

On Windows, building with MinGW fails when your user path contains a space. Run Go inside the `golang:1.26-bookworm` container instead (mount the repo, run `go test ./...`).

`--legacy-peer-deps` works around `react-simple-maps` declaring React ≤18.

Load tests are in `tests/k6`:
- `ingest.js` and `saturation.js` need `API_KEY` and `SITE_ID`.
- `read-under-write.js` also needs `SESSION`, the `ae_session` cookie value.

## Layout

| Path | |
|---|---|
| `cmd/analytics` | `serve` and `backup` subcommands |
| `internal/ingest` | Ring buffer, ingest handler, key cache, flusher and retention |
| `internal/events` | DuckDB schema, writer and stats queries |
| `internal/meta` | SQLite store for users, login sessions, sites and keys |
| `internal/httpapi` | Routes, cookie auth and site ownership checks |
| `internal/enrich`, `internal/analytics` | Event validation and enrichment |
| `sdk/tracker` | `tracker.js`, embedded in the binary |
| `dashboard` | Next.js dashboard |

## API

Ingest uses `Authorization: Bearer <site key>`. Everything else uses the session cookie that login sets.

| | |
|---|---|
| `POST /v1/ingest` | `{"events":[…]}`, 1 to 500 events per request |
| `POST /v1/auth/register`, `/login`, `/logout`, `GET /v1/auth/me` | |
| `GET/POST /v1/sites`, `DELETE /v1/sites/:id` | Creating a site returns its first key |
| `GET /v1/api-keys`, `POST /v1/create-api-key`, `PUT /v1/revoke-api-key` | |
| `GET /v1/sites/:id/{overview,pages,sources,countries,devices,realtime}` | `?from=&to=` in RFC3339, range at most 2 years |
| `GET /health` | |
