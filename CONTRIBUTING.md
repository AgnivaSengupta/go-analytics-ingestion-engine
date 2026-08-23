# Contributing

Thanks for considering a contribution!

## Development setup

Requirements: Go 1.25+, Docker (for the full stack & integration tests), Node 20+ (dashboard only).

```bash
git clone https://github.com/AgnivaSengupta/analytics-engine
cd analytics-engine
go build ./...
go test ./... -count=1
```

Run the full stack locally:

```bash
docker compose up --build
```

## Testing

- `go test ./... -count=1` — unit tests (no external dependencies).
- Integration tests run against a throwaway Postgres database and are skipped
  unless `INTEGRATION_DB_DSN` is set:

  ```bash
  INTEGRATION_DB_DSN=postgres://postgres:postgres@localhost:5432/analytics?sslmode=disable \
    go test ./cmd/worker/... -run Integration -v -count=1
  ```

- CI runs vet, lint, unit tests, and the integration suite with a Postgres
  service container. A PR is mergeable only when CI is green.

## Benchmarks

Performance is a feature of this project. If your change touches the ingest
path, worker pipeline, or query layer, run the relevant benchmark before and
after and include the numbers in your PR:

```bash
go test ./cmd/worker/... -run "^$" -bench BenchmarkCompute -benchmem -benchtime=2s
```

Full-stack procedure and the historical baseline live in `benchmarks/BASELINE.md`.

## Pull requests

1. Keep PRs small and focused; one logical change per PR.
2. Every bug fix must come with a test that fails without the fix.
3. Follow existing code style; `go vet ./...` and `golangci-lint run` must pass.
4. New SQL migrations must be forward-only and idempotent where possible
   (`infra/migrations`, next number in sequence, paired `.up.sql`/`.down.sql`).
5. Describe what changed and why; link any related issue.

## Reporting bugs / requesting features

Use the issue templates. For security vulnerabilities, see `SECURITY.md` —
please do not open public issues for those.
