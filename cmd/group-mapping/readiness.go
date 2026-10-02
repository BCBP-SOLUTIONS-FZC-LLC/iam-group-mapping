package main

import (
	"context"
	"errors"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// healthChecker is the part of *pgcommon.Pool the readiness check needs.
type healthChecker interface {
	Health(ctx context.Context) pgcommon.HealthStatus
}

// errDatabaseUnreachable is /readyz's Postgres failure.
var errDatabaseUnreachable = errors.New("postgres: health check failed")

// dbReadiness is the Postgres Pinger /readyz gates on: platform-pgcommon's
// Pool.Health. A bare pool.Ping has to acquire a connection, so under
// login-time load it waited past the probe's budget on every pod at once,
// every pod went unready together, and a load spike became a full outage.
// Health instead reports a saturated pool healthy without pinging when the
// server answered a query in the last 10 seconds — busy, not down — and
// pings otherwise, so a pool stuck on a blackholed database still fails.
//
// Health skips the ping only on that saturated-and-recently-alive shortcut
// (Saturated and Healthy). Every other result comes from a real ping — a
// saturated pool whose server stopped answering is pinged and reports
// Saturated with Healthy false — so only the shortcut leaves
// iam_group_mapping_db_up untouched: a busy pool cannot mask
// GroupMappingDatabaseDown, and a dead one still drives it to 0.
type dbReadiness struct {
	pool    healthChecker
	metrics *observability.Metrics
}

func newDBReadiness(pool *pgcommon.Pool, metrics *observability.Metrics) *dbReadiness {
	return &dbReadiness{pool: pool, metrics: metrics}
}

// Ping implements httpadapter.Pinger.
func (r *dbReadiness) Ping(ctx context.Context) error {
	hs := r.pool.Health(ctx)
	if !hs.Saturated || !hs.Healthy {
		r.metrics.SetDBUp(hs.Healthy)
	}
	if !hs.Healthy {
		return errDatabaseUnreachable
	}
	return nil
}
