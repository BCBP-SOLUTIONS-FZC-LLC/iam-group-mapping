package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

type fakeDBPool struct {
	err   error
	pings int
}

func (f *fakeDBPool) Ping(context.Context) error { f.pings++; return f.err }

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

func newTestReadiness(t *testing.T, pool dbPool, stats poolStats) (*dbReadiness, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	return &dbReadiness{pool: pool, stats: stats, metrics: metrics}, reg
}

func TestDBReadiness_HealthyPoolPingsAndReportsUp(t *testing.T) {
	pool := &fakeDBPool{}
	r, reg := newTestReadiness(t, pool, func() (bool, int64) { return false, 1 })
	if err := r.Ping(context.Background()); err != nil || pool.pings != 1 {
		t.Fatalf("err=%v pings=%d", err, pool.pings)
	}
	if dbUp(t, reg) != 1 {
		t.Fatal("expected db_up=1")
	}
}

func TestDBReadiness_UnreachableDatabaseReportsDown(t *testing.T) {
	r, reg := newTestReadiness(t, &fakeDBPool{err: errors.New("down")}, func() (bool, int64) { return false, 0 })
	if err := r.Ping(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if dbUp(t, reg) != 0 {
		t.Fatal("expected db_up=0")
	}
}

func TestDBReadiness_BusySaturatedPoolIsReadyWithoutTouchingDBUp(t *testing.T) {
	pool := &fakeDBPool{err: errors.New("never called")}
	acquires := int64(10)
	r, reg := newTestReadiness(t, pool, func() (bool, int64) { acquires += 5; return true, acquires })
	r.metrics.SetDBUp(false)
	for range 2 {
		if err := r.Ping(context.Background()); err != nil {
			t.Fatalf("a saturated pool still acquiring connections is busy, not down: %v", err)
		}
	}
	if pool.pings != 0 {
		t.Fatalf("expected no ping on the busy path, got %d", pool.pings)
	}
	if dbUp(t, reg) != 0 {
		t.Fatal("the busy shortcut must not set db_up")
	}
}

// A saturated pool making no progress (hung database, leaked connections)
// must get a real ping — and fail.
func TestDBReadiness_StuckSaturatedPoolIsPinged(t *testing.T) {
	pool := &fakeDBPool{err: context.DeadlineExceeded}
	r, reg := newTestReadiness(t, pool, func() (bool, int64) { return true, 42 })
	clock := time.Unix(0, 0)
	r.now = func() time.Time { return clock }
	_ = r.Ping(context.Background())  // first probe: records the baseline (progress from 0)
	clock = clock.Add(progressWindow) // one window later, still 42 acquires: stuck
	if err := r.Ping(context.Background()); err == nil {
		t.Fatal("expected a stuck saturated pool to fail readiness")
	}
	if pool.pings != 1 || dbUp(t, reg) != 0 {
		t.Fatalf("expected one real ping reporting down, got pings=%d", pool.pings)
	}
}

// Extra /readyz callers within one probe window must not consume the
// progress delta the kubelet's probe relies on.
func TestDBReadiness_BaselineAdvancesOncePerWindow(t *testing.T) {
	pool := &fakeDBPool{err: context.DeadlineExceeded}
	acquires := int64(100)
	r, _ := newTestReadiness(t, pool, func() (bool, int64) { return true, acquires })
	clock := time.Unix(0, 0)
	r.now = func() time.Time { return clock }

	_ = r.Ping(context.Background()) // baseline 100 at t=0 (progress from 0)
	clock = clock.Add(10 * time.Second)
	acquires = 101                                       // one query completed during the window
	if err := r.Ping(context.Background()); err != nil { // kubelet at t=10: progress, advances baseline
		t.Fatalf("progress in the window must count: %v", err)
	}
	acquires = 102
	clock = clock.Add(2 * time.Second)
	if err := r.Ping(context.Background()); err != nil { // extra caller at t=12: progress vs 101, baseline kept
		t.Fatalf("extra caller: %v", err)
	}
	clock = clock.Add(8 * time.Second)
	if err := r.Ping(context.Background()); err != nil { // kubelet at t=20 still sees 102 > 101
		t.Fatalf("the extra caller consumed the kubelet's progress delta: %v", err)
	}
}

// Even an extra caller right after a window boundary cannot shrink the
// kubelet's comparison below one window: the baseline is always ≥ 10s old.
func TestDBReadiness_ExtraCallerAtBoundaryDoesNotShrinkWindow(t *testing.T) {
	pool := &fakeDBPool{err: context.DeadlineExceeded}
	acquires := int64(0)
	r, _ := newTestReadiness(t, pool, func() (bool, int64) { return true, acquires })
	clock := time.Unix(0, 0)
	r.now = func() time.Time { return clock }

	acquires = 10
	_ = r.Ping(context.Background()) // t=0: cur=10, prev=0
	acquires = 11                    // slow progress: one query per window
	clock = clock.Add(10*time.Second + 10*time.Millisecond)
	if err := r.Ping(context.Background()); err != nil { // extra caller at the boundary: prev=10, cur=11
		t.Fatalf("extra caller: %v", err)
	}
	clock = clock.Add(40 * time.Millisecond)
	if err := r.Ping(context.Background()); err != nil { // kubelet 40ms later still compares with prev=10
		t.Fatalf("kubelet saw no progress after an extra caller advanced the window: %v", err)
	}
	if pool.pings != 0 {
		t.Fatalf("expected no real ping on a progressing pool, got %d", pool.pings)
	}
}
