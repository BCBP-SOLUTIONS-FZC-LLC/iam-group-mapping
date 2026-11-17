package http

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Pinger is satisfied by any dependency this adapter must check for
// readiness. pgcommon.Pool, valkey.Cache, and catalogclient.Client (via
// port.Cache / port.CatalogClient) all already implement it.
type Pinger interface {
	Ping(ctx context.Context) error
}

type healthHandlers struct {
	postgres Pinger
	cache    Pinger
	catalog  Pinger
	// liveness, when set, is the platform-audit outbox runner's Alive: a
	// stalled delivery loop restarts the pod. It is never part of /readyz —
	// an Audit Log outage only grows the backlog (platform-audit §11.6).
	liveness func() error

	cacheCheck   softCheck
	catalogCheck softCheck
}

// healthz is the liveness check: ok if the process can answer HTTP and its
// in-process audit delivery loop (platform-audit's outbox runner) is not
// stalled. It never inspects external dependencies: the runner's Alive
// stays true through an Audit Log or database outage, and fails only when
// the loop itself has stopped making progress.
//
// @Summary      Liveness probe
// @Description  Returns ok if the process can answer HTTP and its audit delivery loop is not stalled. Never inspects external dependencies — see /readyz for those.
// @Tags         infra
// @Produce      json
// @Success      200  {object}  map[string]string
// @Failure      503  {object}  map[string]string
// @Router       /healthz [get]
func (h *healthHandlers) healthz(c *gin.Context) {
	if h.liveness != nil {
		if err := h.liveness(); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unhealthy", "audit_runner": "stalled"})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// readinessTimeout bounds each dependency check. Checks run concurrently,
// so the whole probe answers within this budget — below the kubelet's
// readinessProbe timeoutSeconds (3s), so a slow dependency yields a 503
// JSON body rather than a probe timeout.
const readinessTimeout = 2 * time.Second

// softCheckTTL is how long a Valkey/Catalog check result is reused. Those
// checks never gate readiness, so there is no reason for every pod to hit
// the Catalog Service's department listing on every 10s probe.
const softCheckTTL = 30 * time.Second

// softCheck caches the last result of a non-gating dependency check.
type softCheck struct {
	mu      sync.Mutex
	at      time.Time
	healthy bool
}

func (s *softCheck) status(ctx context.Context, p Pinger) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at.IsZero() || time.Since(s.at) >= softCheckTTL {
		healthy := p.Ping(ctx) == nil
		// A ping cut short by the probe's own deadline or disconnect says
		// nothing about the dependency — report it, but don't cache it.
		if ctx.Err() != nil {
			return statusOf(healthy)
		}
		s.healthy, s.at = healthy, time.Now()
	}
	return statusOf(s.healthy)
}

func statusOf(healthy bool) string {
	if healthy {
		return "ok"
	}
	return "degraded"
}

// readyz gates readiness on Postgres only, and reports Valkey and the
// Catalog Service as "degraded" without failing. Every endpoint needs
// Postgres; Valkey is an advisory cache every read falls back from, and
// only GM-4 writes need the Catalog Service. Gating readiness on either
// would let one soft-dependency outage pull every pod out of the Service
// at once — taking GM-I1 (login-time resolution) down with it.
//
// @Summary      Readiness probe
// @Description  Returns 503 only if Postgres is unreachable. Valkey and the Catalog Service are reported as "degraded" in checks but never fail readiness.
// @Tags         infra
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Failure      503  {object}  map[string]interface{}
// @Router       /readyz [get]
func (h *healthHandlers) readyz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
	defer cancel()

	var pgErr error
	var valkey, catalog string
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); pgErr = h.postgres.Ping(ctx) }()
	go func() { defer wg.Done(); valkey = h.cacheCheck.status(ctx, h.cache) }()
	go func() { defer wg.Done(); catalog = h.catalogCheck.status(ctx, h.catalog) }()
	wg.Wait()

	checks := gin.H{"postgres": "ok", "valkey": valkey, "catalog": catalog}
	status, overall := http.StatusOK, "ok"
	if valkey != "ok" || catalog != "ok" {
		overall = "degraded"
	}
	if pgErr != nil {
		checks["postgres"] = "error"
		status, overall = http.StatusServiceUnavailable, "error"
	}
	c.JSON(status, gin.H{"status": overall, "checks": checks})
}
