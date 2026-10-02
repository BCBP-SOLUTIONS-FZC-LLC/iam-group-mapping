package main

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

type fakeHealth struct {
	status pgcommon.HealthStatus
	calls  int
}

func (f *fakeHealth) Health(context.Context) pgcommon.HealthStatus { f.calls++; return f.status }

// dbUp returns iam_group_mapping_db_up.
func dbUp(t *testing.T, reg *prometheus.Registry) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "iam_group_mapping_db_up" {
			return mf.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatal("iam_group_mapping_db_up not registered")
	return 0
}

func newTestReadiness(t *testing.T, status pgcommon.HealthStatus) (*dbReadiness, *fakeHealth, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	pool := &fakeHealth{status: status}
	return &dbReadiness{pool: pool, metrics: metrics}, pool, reg
}

func TestDBReadiness_HealthyReportsUp(t *testing.T) {
	r, pool, reg := newTestReadiness(t, pgcommon.HealthStatus{Healthy: true})
	if err := r.Ping(context.Background()); err != nil || pool.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, pool.calls)
	}
	if dbUp(t, reg) != 1 {
		t.Fatal("expected db_up=1")
	}
}

func TestDBReadiness_UnhealthyReportsDown(t *testing.T) {
	r, _, reg := newTestReadiness(t, pgcommon.HealthStatus{Healthy: false})
	if err := r.Ping(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if dbUp(t, reg) != 0 {
		t.Fatal("expected db_up=0")
	}
}

// A saturated pool the server is still answering is busy, not down: ready,
// and db_up keeps the value of the last real ping.
func TestDBReadiness_SaturatedButAliveIsReadyWithoutTouchingDBUp(t *testing.T) {
	r, pool, reg := newTestReadiness(t, pgcommon.HealthStatus{Healthy: true})
	if err := r.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	pool.status = pgcommon.HealthStatus{Healthy: false}
	_ = r.Ping(context.Background())
	pool.status = pgcommon.HealthStatus{Healthy: true, Saturated: true}
	if err := r.Ping(context.Background()); err != nil {
		t.Fatalf("saturated but alive must be ready, got %v", err)
	}
	if dbUp(t, reg) != 0 {
		t.Fatal("the saturated shortcut must not set db_up")
	}
}

// A saturated pool the server has stopped answering was really pinged:
// readiness fails and db_up drops to 0, so GroupMappingDatabaseDown fires
// when every connection is stuck on a dead database.
func TestDBReadiness_SaturatedAndSilentFails(t *testing.T) {
	r, pool, reg := newTestReadiness(t, pgcommon.HealthStatus{Healthy: true})
	if err := r.Ping(context.Background()); err != nil || dbUp(t, reg) != 1 {
		t.Fatalf("setup: err=%v db_up=%v", err, dbUp(t, reg))
	}
	pool.status = pgcommon.HealthStatus{Healthy: false, Saturated: true}
	if err := r.Ping(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if dbUp(t, reg) != 0 {
		t.Fatal("a failed ping on a saturated pool must set db_up=0")
	}
}
