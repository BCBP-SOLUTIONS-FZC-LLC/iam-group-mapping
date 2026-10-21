package http

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"

	// Blank import for its init()-time swag.Register call, which is what
	// gin-swagger's WrapHandler below actually serves at /swagger/index.html.
	// Regenerate this package with `make swag` after changing any handler's
	// `// @…` annotations or cmd/group-mapping/swagger_info.go.
	_ "github.com/bcbp/group-mapping-jit-config/docs/swagger"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// serviceName is the OTel tracer scope and Prometheus "service" const label
// gincommon.ObservabilityMiddlewares registers everything under.
const serviceName = observability.ServiceName

// resolveServiceName returns the same ServiceName
// cmd/group-mapping/telemetry.go's gincommonConfig resolves — APP_NAME
// when set, otherwise serviceName. Composition-root calls
// ObservabilityMiddlewares once at startup (metrics registration) and
// NewRouter below calls it again (the actual middleware slice); resolving
// ServiceName independently with a hardcoded constant here would let the
// two calls disagree whenever APP_NAME is customized (e.g. a per-cell
// deployment), producing metrics/traces/logs that can't agree on which
// service they belong to.
func resolveServiceName() string {
	if v := os.Getenv("APP_NAME"); v != "" {
		return v
	}
	return serviceName
}

// apiSecurityHeaders sets defensive response headers on every route. API
// responses are JSON and never meant to be framed, sniffed, or rendered as
// a document, hence a deny-everything CSP; the docs routes replace it with
// the CSP their UI needs (see the docs surface in NewRouter). Tenant
// configuration must not be kept by shared caches.
func apiSecurityHeaders(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	c.Next()
}

// errNoIdentity is the 401 for a request with no (or a malformed)
// gateway-verified identity.
func errNoIdentity() *problem.Error {
	return problem.NewUnauthorizedError("A gateway-verified caller identity is required.")
}

// errForbidden is the 403 for both a missing role and another tenant's
// path (GM-D9): one detail, so the response never discloses which check
// failed.
func errForbidden() *problem.Error {
	return problem.NewForbiddenError("The caller may not perform this operation on this tenant.")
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
			gincommon.AbortWithProblem(c, errNoIdentity())
			return
		}
		for _, have := range rc.Roles {
			if _, matched := want[have]; matched {
				c.Next()
				return
			}
		}
		gincommon.AbortWithProblem(c, errForbidden())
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
			gincommon.AbortWithProblem(c, errNoIdentity())
			return
		}
		callerTenantID, err := uuid.Parse(rc.TenantID)
		if err != nil {
			// A malformed x-tenant-id is a gateway misconfiguration, not a
			// client error — deny rather than guess.
			gincommon.AbortWithProblem(c, errNoIdentity())
			return
		}
		pathTenantID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			// Malformed path segment: let the handler's own parseTenantID
			// produce the standard INVALID_REQUEST problem instead of
			// this middleware reporting a misleading 403/401.
			c.Next()
			return
		}
		if callerTenantID != pathTenantID {
			gincommon.AbortWithProblem(c, errForbidden())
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
			gincommon.AbortWithProblem(c, problem.NewError(problem.TypeUnsupportedMediaType, "Content-Type must be application/json."))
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
var requiredPublicRoles = []string{"tenant_admin", "tenant_owner"}

// requestTimeout bounds every route on both engines (gincommon
// Config.RequestTimeout) to a per-request context deadline, independent of
// and well under the HTTP server's own 30s WriteTimeout
// (cmd/group-mapping/main.go) — so a slow Postgres/Valkey/Catalog Service
// call is canceled and answered with an explicit 503 instead of running for
// the server's full write budget. /readyz sets its own shorter 2s deadline
// inside it. 15s covers the Catalog Service client's own 5s timeout
// (catalogclient.NewClient) plus DB/cache round-trips with margin to
// spare, while still leaving the server time to write the timeout response
// itself before WriteTimeout fires.
const requestTimeout = 15 * time.Second

// maxBodyBytes caps request bodies for POST/PUT/PATCH. Without this cap a
// client can force the server to buffer an arbitrarily large payload into
// memory. When the body exceeds the limit, http.MaxBytesReader causes
// ShouldBindJSON to return an *http.MaxBytesError, which
// gincommon.ShouldBindJSON maps to 413 PAYLOAD_TOO_LARGE.
const maxBodyBytes int64 = 1 << 20 // 1 MiB

// maxBodySize wraps the request body with an http.MaxBytesReader for any
// method that can carry a body (POST/PUT/PATCH), so oversized payloads are
// rejected at the JSON-decode layer (413) rather than being buffered in full.
func maxBodySize() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			if c.Request.Body != nil {
				c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
			}
		}
		c.Next()
	}
}

// Router builds and owns the two Gin engines for this service: the public
// engine (tenant-admin APIs, health checks, docs) and the internal engine
// (GM-I1 only). They are served on separate listeners (HTTP_PORT and
// INTERNAL_HTTP_PORT) because the tenant-admin API trusts gateway-set
// identity headers: sharing one port meant any pod allowed to reach GM-I1
// could also reach /api/v1 and forge x-tenant-roles: tenant_owner. With two
// ports a NetworkPolicy (L4) can grant internal callers the internal port
// only, and the gateway the public port only.
type Router struct {
	engine   *gin.Engine
	internal *gin.Engine
}

// newEngine returns a Gin engine carrying the middleware every listener
// shares: JSON 404/405 envelopes, security headers, the body cap, and
// gincommon's observability bundle.
func newEngine(logger port.Logger, buildVersion, environment string) *gin.Engine {
	engine := gin.New()
	// Return 405 Method Not Allowed (not 404) when a request's method
	// doesn't match any route registered for that path.
	engine.HandleMethodNotAllowed = true
	// Unknown routes and wrong methods answer with the same RFC 9457
	// problem+json envelope as every other error, not Gin's plain-text
	// defaults, so clients parse one error shape everywhere.
	engine.NoRoute(func(c *gin.Context) {
		gincommon.AbortWithProblem(c, problem.NewNotFoundError("No route matches the request path."))
	})
	engine.NoMethod(func(c *gin.Context) {
		gincommon.AbortWithProblem(c, problem.NewError(problem.TypeMethodNotAllowed, "The route does not support the request method."))
	})
	engine.Use(apiSecurityHeaders)
	// Limit request bodies to 1 MiB globally for POST/PUT/PATCH.
	engine.Use(maxBodySize())
	// Panic recovery, request-id, OTel HTTP server span, correlation
	// headers, Prometheus platform_http_* metrics, and structured http_request
	// logging — gincommon's ObservabilityMiddlewares bundle, matching
	// iam-realm-provisioner / iam-org-membership. Composition root calls
	// the same function first so business/events/pgcommon collectors land
	// on gincommon.MetricsRegisterer; this repeats that identity (gincommon
	// rejects a different one), with the environment from MetricsEnvironment.
	// RequestTimeout is gincommon's preferred form of TimeoutMiddleware: the
	// bundle installs it innermost, so metrics, the access log and the server
	// span record the same 503 the client receives on a timeout.
	engine.Use(gincommon.ObservabilityMiddlewares(gincommon.Config{
		Logger:         logger,
		ServiceName:    resolveServiceName(),
		BuildVersion:   buildVersion,
		Domain:         observability.Domain,
		Environment:    observability.MetricsEnvironment(environment),
		RequestTimeout: requestTimeout,
	})...)
	engine.Use(requestIDToContext)
	engine.Use(callerTenantIDToContext)
	return engine
}

// requestIDToContext copies the correlation ID gincommon's RequestIDMiddleware
// stored on the *gin.Context into the request's context.Context, so outbound
// clients that only see a context (catalogclient) can forward x-request-id.
func requestIDToContext(c *gin.Context) {
	if id := gincommon.RequestIDFromContext(c); id != "" {
		c.Request = c.Request.WithContext(observability.WithRequestID(c.Request.Context(), id))
	}
	c.Next()
}

// callerTenantIDToContext copies the caller's tenant ID from gincommon's
// RequestContext into the request's context.Context, so catalogclient can
// forward the real x-tenant-id instead of the uuid.Nil placeholder
// (CAT-GAP-008 fix). Catalog Service's IdentityBridgeMiddleware requires a
// well-formed UUID in x-tenant-id on every route; CAT-I1 is a cross-tenant
// endpoint so it never uses the value in business logic, but sending the
// real caller tenant removes the fragile dependency on uuid.Nil being accepted.
func callerTenantIDToContext(c *gin.Context) {
	if rc, ok := gincommon.RequestContext(c); ok && rc.TenantID != "" {
		c.Request = c.Request.WithContext(observability.WithCallerTenantID(c.Request.Context(), rc.TenantID))
	}
	c.Next()
}

// NewRouter wires every route: the public tenant-admin APIs (RBAC via
// platform-gincommon, JWT already validated upstream) and health checks on
// the public engine, and the internal mTLS-only JIT resolution API (no
// RBAC, tenant isolation from RLS alone) on the internal engine.
func NewRouter(
	svc port.GroupMappingService,
	postgres Pinger,
	cache Pinger,
	catalog Pinger,
	logger port.Logger,
	tracer observability.Tracer,
	metrics *observability.Metrics,
	buildVersion string,
	docs DocsConfig,
	auditClient port.AuditLogClient,
) *Router {
	gin.SetMode(gin.ReleaseMode)
	engine := newEngine(logger, buildVersion, docs.Environment)
	internalEngine := newEngine(logger, buildVersion, docs.Environment)

	var auditSem chan struct{}
	if auditClient != nil {
		auditSem = make(chan struct{}, auditWorkerCap)
	}
	h := &handlers{svc: svc, tracer: tracer, logger: observability.NewSlogStyleLogger(logger), metrics: metrics, auditClient: auditClient, auditSem: auditSem}
	hc := &healthHandlers{postgres: postgres, cache: cache, catalog: catalog}

	public := engine.Group("/api/v1/tenants/:id/group-mappings")
	public.Use(requireJSONContentType())
	// The logger receives gincommon's warn-level audit entry for every
	// rejected request (401 missing/invalid identity, 400 ambiguous headers
	// or invalid roles); with a nil logger they are silently dropped.
	public.Use(gincommon.ProtectedMiddlewares(gincommon.Config{Logger: logger})...)
	public.Use(requireRoles(requiredPublicRoles...))
	public.Use(requireOwnTenant())
	public.GET("/department-roles", h.getDeptRoleMappings)
	public.PUT("/department-roles", h.putDeptRoleMappings)
	public.GET("/departments", h.getDeptMappings)
	public.PUT("/departments", h.putDeptMappings)
	public.PUT("/tenant-roles", h.putTenantRoleMappings)
	public.GET("/tenant-roles", h.getTenantRoleMappings)

	internal := internalEngine.Group("/internal/tenants/:id")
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
				// Constant-time: a plain != leaks the token's matching
				// prefix length through response timing.
				if subtle.ConstantTimeCompare([]byte(c.GetHeader("Authorization")), []byte("Bearer "+docs.AuthToken)) != 1 {
					gincommon.AbortWithProblem(c, problem.NewUnauthorizedError("A valid docs bearer token is required."))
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

	// The timeout counter's series exist at 0 for every API route, so the
	// alert's increase() sees the first timeout after a restart.
	for _, e := range []*gin.Engine{engine, internalEngine} {
		for _, r := range e.Routes() {
			if strings.HasPrefix(r.Path, "/api/") || strings.HasPrefix(r.Path, "/internal/") {
				metrics.InitRequestTimeoutSeries(r.Path)
			}
		}
	}

	return &Router{engine: engine, internal: internalEngine}
}

// Handler returns the public http.Handler (HTTP_PORT): tenant-admin APIs,
// health checks and docs. It does not serve /internal/*.
func (r *Router) Handler() http.Handler { return r.engine }

// InternalHandler returns the internal http.Handler (INTERNAL_HTTP_PORT):
// GM-I1 only.
func (r *Router) InternalHandler() http.Handler { return r.internal }
