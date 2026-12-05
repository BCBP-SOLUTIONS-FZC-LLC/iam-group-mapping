# Load tests

`k6-group-mapping.js` drives the service's real traffic mix: GM-I1
group resolution (the login-time hot path) at a configurable arrival rate,
plus GM-1 admin reads and a trickle of GM-2 full-replacement writes. Its
thresholds encode SLO-1 (GM-I1 p99 < 100 ms) and a < 1% error budget.

## Running

Use an isolated database and cache so load-test tenants don't mix with your
dev data:

```bash
docker run -d --rm --name gm-load-pg -e POSTGRES_DB=group_mapping \
  -e POSTGRES_USER=group_mapping -e POSTGRES_PASSWORD=group_mapping \
  -p 5545:5432 postgres:19-alpine
docker run -d --rm --name gm-load-valkey -p 6389:6379 valkey/valkey:9.2.1-alpine
make docker-up   # floci (SQS) only needs to exist for startup

set -a; . ./.env.example; set +a
HTTP_PORT=8095 METRICS_PORT=9095 VALKEY_ADDR=localhost:6389 PG_MAX_CONNS=20 \
DATABASE_URL='postgres://group_mapping_app:group_mapping_app_dev_password@localhost:5545/group_mapping?sslmode=disable' \
MIGRATION_DATABASE_URL='postgres://group_mapping:group_mapping@localhost:5545/group_mapping?sslmode=disable' \
  go run ./cmd/group-mapping &

docker run --rm -i -e BASE_URL=http://host.docker.internal:8095 -e RATE=200 \
  grafana/k6 run - < test/load/k6-group-mapping.js

docker rm -f gm-load-pg gm-load-valkey
```

Knobs: `RATE` (GM-I1 req/s at plateau), `DURATION`, `TENANTS`,
`GROUPS_PER_TENANT`. Each resolution sends 8 mapped + 3 unmapped groups.

## Baseline (2026-09-29, one pod, `PG_MAX_CONNS=20`, laptop, no PgBouncer)

| GM-I1 rate | Requests | Errors | p50 | p95 | p99 | SLO-1 |
|---|---|---|---|---|---|---|
| 200/s | ~17k | 0 | 2.0 ms | 3.6 ms | 6.1 ms | met |
| ~800/s sustained (1000/s offered, 595 dropped) | ~68k | 0 | 3.2 ms | 47.8 ms | 158 ms | **missed** |

A single pod keeps GM-I1 inside its SLO well past 200/s but saturates
around 800/s: latency (not errors) degrades first, as each call holds three
pool connections at once. Size replicas so steady-state GM-I1 traffic stays
at or below ~400/s per pod, and re-run against the target environment
(behind PgBouncer, real RDS) before trusting these numbers for capacity
planning — a laptop with Postgres in Docker is not production.
