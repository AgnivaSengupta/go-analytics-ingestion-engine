#!/usr/bin/env bash
# Seeds a benchmark site + public ingest API key into the benchmark compose
# stack (benchmarks/docker-compose.bench.yml, project "bench") and prints the
# SITE_ID and API_KEY to export before running k6:
#
#   eval "$(./benchmarks/seed-benchmark-site.sh)"
#   k6 run -e BASE_URL=http://localhost:8081 -e API_KEY=$API_KEY -e SITE_ID=$SITE_ID ...
set -euo pipefail

cd "$(dirname "$0")/.."

API_KEY="bm_local_benchmark_key_2026"
KEY_HASH=$(printf '%s' "$API_KEY" | sha256sum | cut -d' ' -f1)

docker compose -f benchmarks/docker-compose.bench.yml -p bench exec -T postgres \
  psql -U postgres -d analytics -v ON_ERROR_STOP=1 <<SQL
INSERT INTO users (id, name, email, password_hash)
VALUES ('00000000-0000-0000-0000-000000000b01', 'benchmark', 'benchmark@bench.local', 'not-a-real-hash')
ON CONFLICT (email) DO NOTHING;

INSERT INTO sites (id, name, url, user_id)
VALUES ('00000000-0000-0000-0000-000000000b02', 'benchmark', 'https://bench.local', '00000000-0000-0000-0000-000000000b01')
ON CONFLICT (id) DO NOTHING;

INSERT INTO api_keys (id, name, site_id, user_id, key_hash, key_type)
VALUES ('00000000-0000-0000-0000-000000000b03', 'benchmark', '00000000-0000-0000-0000-000000000b02', '00000000-0000-0000-0000-000000000b01', '$KEY_HASH', 'public')
ON CONFLICT (key_hash) DO NOTHING;
SQL

echo "export SITE_ID=00000000-0000-0000-0000-000000000b02"
echo "export API_KEY=$API_KEY"
