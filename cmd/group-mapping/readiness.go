package main

import (
	"context"
	"sync"
	"time"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// dbPool is the part of *pgcommon.Pool the readiness check needs.
type dbPool interface {
	Ping(ctx context.Context) error
}

// poolStats reports whether every connection is checked out, and the
// cumulative count of successful acquires (pgxpool.Stat.AcquireCount).
type poolStats func() (saturated bool, acquires int64)

// dbReadiness is the Postgres Pinger /readyz gates on. It differs from a
// bare pool.Ping in one way: a saturated pool that is still making progress
// is busy, not down. Ping has to acquire a connection, so under login-time
// load it waited past the probe's 2s budget on every pod at once, every pod
// went unready together, and a load spike became a full outage.
//
// "Making progress" is the guard: connections were successfully acquired
// since the previous probe, i.e. queries are completing and releasing them.
// A saturated pool with no new acquires — every connection stuck on a
// blackholed database, or leaked — gets a real Ping and fails like any
// outage. The shortcut never touches iam_group_mapping_db_up: only a real Ping
// sets it, so a busy pool cannot mask GroupMappingDatabaseDown.
type dbReadiness struct {
	pool    dbPool
	stats   poolStats
	metrics *observability.Metrics

	// Two samples of the acquire count: cur is the newest (taken at most
	// once per progressWindow); prev is the one before it, so it is always
	// at least one window old. Progress is judged against prev.
	mu          sync.Mutex
	prevAcquire int64
	curAcquire  int64
	curAt       time.Time
	now         func() time.Time
}

// progressWindow is the minimum age of the acquire-count baseline — the
// kubelet's readiness period (10s). A baseline advanced by whoever called
// /readyz last let an extra caller (a deploy gate, a curl, a duplicated
// probe) landing just before the kubelet's probe shrink the kubelet's
// comparison window to milliseconds, so it saw "no progress" on a busy
// pool, pinged, timed out, and pulled the pod. Comparing against a sample
// at least one window old makes the result independent of who else calls.
const progressWindow = 10 * time.Second

func newDBReadiness(pool *pgcommon.Pool, metrics *observability.Metrics) *dbReadiness {
	return &dbReadiness{
		pool: pool,
		stats: func() (bool, int64) {
			st := pool.Stat()
			return st.MaxConns() > 0 && st.AcquiredConns() >= st.MaxConns(), st.AcquireCount()
		},
		metrics: metrics,
		now:     time.Now,
	}
}

// Ping implements httpadapter.Pinger.
func (r *dbReadiness) Ping(ctx context.Context) error {
	if r.stats != nil {
		saturated, acquires := r.stats()
		now := time.Now
		if r.now != nil {
			now = r.now
		}
		r.mu.Lock()
		if t := now(); r.curAt.IsZero() || t.Sub(r.curAt) >= progressWindow {
			r.prevAcquire, r.curAcquire, r.curAt = r.curAcquire, acquires, t
		}
		progressed := acquires > r.prevAcquire
		r.mu.Unlock()
		if saturated && progressed {
			return nil
		}
	}
	err := r.pool.Ping(ctx)
	r.metrics.SetDBUp(err == nil)
	return err
}
