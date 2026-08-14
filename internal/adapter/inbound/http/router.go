package http

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	gincommon "github.com/bcbp/platform-gincommon"

	// Blank import for its init()-time swag.Register call, which is what
	// gin-swagger's WrapHandler below actually serves at /swagger/index.html.
	// Regenerate this package with `make swag` after changing any handler's
	// `// @…` annotations or cmd/group-mapping/swagger_info.go.
	_ "github.com/bcbp/group-mapping-jit-config/docs/swagger"
)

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
	engine.Use(gincommon.RequestContextMiddleware())
	engine.Use(gincommon.Recovery(logger))
	engine.Use(gincommon.Logger(logger))
	engine.Use(metricsMiddleware(metrics))

	h := &handlers{svc: svc, logger: logger, tracer: tracer}
	hc := &healthHandlers{postgres: postgres, cache: cache, catalog: catalog}

	public := engine.Group("/api/v1/tenants/:id/group-mappings")
	public.Use(gincommon.RequireRoles(requiredPublicRoles...))
	public.GET("/department-roles", h.getDeptRoleMappings)
	public.PUT("/department-roles", h.putDeptRoleMappings)
	public.GET("/departments", h.getDeptMappings)
	public.PUT("/departments", h.putDeptMappings)
	public.PUT("/tenant-roles", h.putTenantRoleMappings)
	public.GET("/tenant-roles", h.getTenantRoleMappings)

	internal := engine.Group("/internal/tenants/:id")
	internal.POST("/group-resolution", h.resolveGroups)

	engine.GET("/healthz", hc.healthz)
	engine.GET("/readyz", hc.readyz)

	// Docs surface: a landing page linking both spec formats, the raw
	// hand-maintained specs, and an interactive Swagger UI (custom BCBP
	// theme) generated from handler annotations (see
	// cmd/group-mapping/swagger_info.go, `make swag`). None of it carries
	// RBAC — it's documentation, not data — but in production it's off by
	// default (DocsConfig.Enabled) and, if DOCS_AUTH_TOKEN is set, gated
	// behind a bearer token so it isn't exposed to the open internet.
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
		engine.GET("/openapi.yaml", secHeaders, authMiddleware, serveOpenAPISpec)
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
