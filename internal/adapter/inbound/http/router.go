package http

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"

	// Blank import for its init()-time swag.Register call, which is what
	// gin-swagger's WrapHandler below actually serves at /swagger/index.html.
	// Regenerate this package with `make swag` after changing any handler's
	// `// @…` annotations or cmd/group-mapping/swagger_info.go.
	_ "github.com/bcbp/group-mapping-jit-config/docs/swagger"
)

// requestIDContextKey is the gin.Context key requestIDMiddleware stores the
// per-request correlation id under; respondError (errors.go) reads it back.
const requestIDContextKey = "requestID"

// requestIDMiddleware assigns (or echoes) a per-request correlation id,
// independent of platform-gincommon: real gincommon only exposes request-id
// tracking bundled inside its own ObservabilityMiddlewares, which this
// service deliberately does not adopt (see recoveryMiddleware's doc comment)
// so this stays a small local concern.
func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID := c.GetHeader("X-Request-Id")
		if requestID == "" {
			requestID = uuid.NewString()
		}
		c.Set(requestIDContextKey, requestID)
		c.Header("X-Request-Id", requestID)
		c.Next()
	}
}

// recoveryMiddleware recovers from panics in downstream handlers, logs them
// with request correlation, and responds with the standard
// internal_server_error envelope instead of crashing the process.
//
// This — like loggingMiddleware and requestIDMiddleware — is deliberately
// NOT sourced from platform-gincommon: the real library only bundles
// recovery/logging/tracing/metrics together inside ObservabilityMiddlewares,
// which also registers its own Prometheus HTTP metrics under different
// names than this service's group_mapping_requests_total /
// group_mapping_request_duration_seconds — names the production
// PrometheusRule alerts (deploy/helm/group-mapping/templates/prometheusrule.yaml)
// depend on verbatim. Adopting the bundle would silently break alerting, so
// this service keeps its own otelgin + metricsMiddleware + these three small
// middlewares instead of the bundle, using real gincommon only for tenant
// identity/RBAC (ProtectedMiddlewares, RequestContext) below.
func recoveryMiddleware(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.ErrorContext(c.Request.Context(), "panic_recovered",
					slog.Any("panic", rec),
					slog.String("request_id", c.GetString(requestIDContextKey)),
				)
				respondError(c, http.StatusInternalServerError, "internal_server_error")
			}
		}()
		c.Next()
	}
}

// loggingMiddleware emits one structured slog record per request, tagged
// with trace_id (from the OTel span otelgin already started) and request_id.
func loggingMiddleware(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		traceID := ""
		if span := trace.SpanContextFromContext(c.Request.Context()); span.HasTraceID() {
			traceID = span.TraceID().String()
		}
		logger.LogAttrs(c.Request.Context(), slog.LevelInfo, "http_request",
			slog.String("trace_id", traceID),
			slog.String("request_id", c.GetString(requestIDContextKey)),
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.Int("status", c.Writer.Status()),
			slog.Duration("latency", time.Since(start)),
		)
	}
}

// requireRoles rejects the request with 403 unless the caller's real
// gincommon RequestContext carries at least one of the given roles.
// Must run after gincommon.ProtectedMiddlewares.
func requireRoles(roles ...string) gin.HandlerFunc {
	want := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		want[r] = struct{}{}
	}
	return func(c *gin.Context) {
		rc, ok := gincommon.RequestContext(c)
		if !ok {
			respondError(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		for _, have := range rc.Roles {
			if _, matched := want[have]; matched {
				c.Next()
				return
			}
		}
		respondError(c, http.StatusForbidden, "forbidden")
	}
}

// requireOwnTenant rejects the request with 403 unless the authenticated
// caller's own tenant (rc.TenantID, from the gateway-verified JWT) matches
// the ":id" path parameter this request targets.
//
// Without this check, a tenant_admin/owner authenticated for tenant A could
// read or write tenant B's mappings simply by putting tenant B's UUID in the
// URL: RLS faithfully scopes every query to whatever tenant id it's given,
// so it cannot by itself stop the application layer from handing it the
// wrong one. This is the application-layer half of tenant isolation that
// RLS's database-layer half depends on — see LLD amendment GM-D9
// (ARCHITECTURE.md § Threat model).
//
// Must run after gincommon.ProtectedMiddlewares and on a route group whose
// path includes an ":id" tenant parameter. Deliberately not applied to the
// internal GM-I1 group-resolution route: that route is mTLS-only,
// service-to-service, with no per-caller "own tenant" concept — the
// network boundary is its trust boundary, not a caller identity comparison.
func requireOwnTenant() gin.HandlerFunc {
	return func(c *gin.Context) {
		rc, ok := gincommon.RequestContext(c)
		if !ok {
			respondError(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		callerTenantID, err := uuid.Parse(rc.TenantID)
		if err != nil {
			// A malformed x-tenant-id is a gateway misconfiguration, not a
			// client error — deny rather than guess.
			respondError(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		pathTenantID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			// Malformed path segment: let the handler's own parseTenantID
			// produce the standard invalid_request response instead of
			// this middleware reporting a misleading 403/401.
			c.Next()
			return
		}
		if callerTenantID != pathTenantID {
			respondError(c, http.StatusForbidden, "forbidden")
			return
		}
		c.Next()
	}
}

// requireJSONContentType rejects POST/PUT/PATCH requests carrying a body
// that don't declare Content-Type: application/json, mirroring the
// sibling iam-user-profile service's RequireJSONContentType. gin's own
// ShouldBindJSON never checks Content-Type — it happily decodes a JSON
// body sent as e.g. text/plain — so without this, GM-2/GM-4/GM-5 accept
// any Content-Type as long as the body itself parses as JSON.
func requireJSONContentType() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch:
		default:
			c.Next()
			return
		}
		if c.Request.ContentLength == 0 {
			c.Next()
			return
		}
		if c.ContentType() != "application/json" {
			respondError(c, http.StatusUnsupportedMediaType, "unsupported_media_type")
			return
		}
		c.Next()
	}
}

// DocsConfig controls whether — and how — the interactive docs surface
// (landing page, Swagger UI, raw specs) is exposed. Outside production it's
// always on; in production it's opt-in via Enabled and, if AuthToken is set,
// gated behind a bearer token so the API surface isn't exposed to the open
// internet by default.
type DocsConfig struct {
	Environment string
	Enabled     bool
	AuthToken   string
}

func (d DocsConfig) active() bool {
	return d.Environment != "production" || d.Enabled
}

// requiredPublicRoles are the RequestContext roles allowed to call every
// GM-1..GM-6 tenant-admin configuration endpoint.
var requiredPublicRoles = []string{"tenant_admin", "owner"}

// requestTimeout bounds every GM-1..GM-6 / GM-I1 handler to a per-request
// context deadline, independent of and well under the HTTP server's own
// 30s WriteTimeout (cmd/group-mapping/main.go) — so a slow Postgres/Valkey/
// Catalog Service call is canceled and answered with an explicit 503
// (gincommon.TimeoutMiddleware) instead of running for the server's full
// write budget. 15s covers the Catalog Service client's own 5s timeout
// (catalogclient.NewClient) plus DB/cache round-trips with margin to
// spare, while still leaving the server time to write the timeout response
// itself before WriteTimeout fires.
const requestTimeout = 15 * time.Second

// Router builds and owns the Gin engine for this service.
type Router struct {
	engine *gin.Engine
}

// NewRouter wires every route: the public tenant-admin APIs (RBAC via
// platform-gincommon, JWT already validated upstream), the internal
// mTLS-only JIT resolution API (no RBAC, tenant isolation from RLS alone),
// and the health checks.
func NewRouter(
	svc port.GroupMappingService,
	postgres Pinger,
	cache Pinger,
	catalog Pinger,
	metrics *observability.Metrics,
	logger *slog.Logger,
	tracer trace.Tracer,
	docs DocsConfig,
) *Router {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.Use(otelgin.Middleware("group-mapping-jit-config"))
	engine.Use(requestIDMiddleware())
	engine.Use(recoveryMiddleware(logger))
	engine.Use(loggingMiddleware(logger))
	engine.Use(metricsMiddleware(metrics))

	h := &handlers{svc: svc, logger: logger, tracer: tracer}
	hc := &healthHandlers{postgres: postgres, cache: cache, catalog: catalog}

	public := engine.Group("/api/v1/tenants/:id/group-mappings")
	// TimeoutMiddleware first, per gincommon's own recommendation, so the
	// deadline covers every middleware and handler that follows in this group.
	public.Use(gincommon.TimeoutMiddleware(requestTimeout))
	public.Use(requireJSONContentType())
	public.Use(gincommon.ProtectedMiddlewares(gincommon.Config{})...)
	public.Use(requireRoles(requiredPublicRoles...))
	public.Use(requireOwnTenant())
	public.GET("/department-roles", h.getDeptRoleMappings)
	public.PUT("/department-roles", h.putDeptRoleMappings)
	public.GET("/departments", h.getDeptMappings)
	public.PUT("/departments", h.putDeptMappings)
	public.PUT("/tenant-roles", h.putTenantRoleMappings)
	public.GET("/tenant-roles", h.getTenantRoleMappings)

	internal := engine.Group("/internal/tenants/:id")
	internal.Use(gincommon.TimeoutMiddleware(requestTimeout))
	internal.Use(requireJSONContentType())
	internal.POST("/group-resolution", h.resolveGroups)

	engine.GET("/healthz", hc.healthz)
	engine.GET("/readyz", hc.readyz)

	// Docs surface: a landing page linking an interactive Swagger UI
	// (custom BCBP theme) generated from handler annotations (see
	// cmd/group-mapping/swagger_info.go, `make swag`) — the only REST API
	// doc surface — plus the hand-maintained raw AsyncAPI spec. None of it
	// carries RBAC — it's documentation, not data — but in production it's
	// off by default (DocsConfig.Enabled) and, if DOCS_AUTH_TOKEN is set,
	// gated behind a bearer token so it isn't exposed to the open internet.
	if docs.active() {
		secHeaders := func(c *gin.Context) {
			c.Header("X-Frame-Options", "DENY")
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Content-Security-Policy",
				"default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; "+
					"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
					"img-src 'self' data:; font-src 'self' data: https://fonts.gstatic.com; "+
					"connect-src 'self'")
			c.Next()
		}

		var authMiddleware gin.HandlerFunc = func(c *gin.Context) { c.Next() }
		if docs.Environment == "production" && docs.AuthToken != "" {
			authMiddleware = func(c *gin.Context) {
				if c.GetHeader("Authorization") != "Bearer "+docs.AuthToken {
					c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
						"code":    "unauthorized",
						"message": "docs require Authorization: Bearer <DOCS_AUTH_TOKEN>",
					})
					return
				}
				c.Next()
			}
		}

		stdSwagger := ginSwagger.WrapHandler(swaggerFiles.Handler)
		asyncCatalog := &asyncAPICatalogHandler{environment: docs.Environment}
		engine.GET("/", secHeaders, authMiddleware, serveDocsLandingPage)
		engine.GET("/docs", secHeaders, authMiddleware, serveDocsLandingPage)
		engine.GET("/asyncapi", secHeaders, authMiddleware, asyncCatalog.handle)
		engine.GET("/asyncapi.yaml", secHeaders, authMiddleware, serveAsyncAPISpec)
		engine.GET("/swagger/*any", secHeaders, authMiddleware, func(c *gin.Context) {
			switch {
			case strings.HasSuffix(c.Request.URL.Path, "/index.css"):
				SwaggerThemeHandler(c)
			case strings.HasSuffix(c.Request.URL.Path, "/swagger-initializer.js"):
				SwaggerInitializerHandler(c)
			default:
				stdSwagger(c)
			}
		})
	}

	return &Router{engine: engine}
}

// Handler returns the http.Handler to serve.
func (r *Router) Handler() http.Handler { return r.engine }

// metricsMiddleware records group_mapping_requests_total and
// group_mapping_request_duration_seconds, tagged by the matched route
// template (never the raw path, to keep label cardinality bounded
// regardless of how many distinct tenant ids are requested).
func metricsMiddleware(metrics *observability.Metrics) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		ctx := c.Request.Context()
		metrics.RecordRequest(ctx, c.Request.Method, route, c.Writer.Status())
		metrics.RecordRequestDuration(ctx, c.Request.Method, route, time.Since(start).Seconds())
	}
}
