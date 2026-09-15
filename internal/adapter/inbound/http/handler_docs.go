package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/api"
)

// serveAsyncAPISpec returns the raw AsyncAPI 3.0 spec documenting the one
// event this service ever consumes (TenantMembershipsPurged). This service
// publishes zero events, so there is nothing else to describe here. The
// spec itself is embedded exactly once, at compile time, by api/embed.go —
// see that file's doc comment for why (single source of truth, no
// hand-synced duplicate under this package, no disk read at runtime). The
// REST contract has no equivalent hand-maintained spec — the generated
// Swagger 2.0 spec served interactively at /swagger (see
// cmd/group-mapping/swagger_info.go) is the only REST API doc surface.
func serveAsyncAPISpec(c *gin.Context) {
	c.Data(http.StatusOK, "application/yaml; charset=utf-8", api.AsyncAPISpec)
}

const docsLandingPageHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>group-mapping-jit-config — API docs</title>
  <style>
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Helvetica, Arial, sans-serif; max-width: 720px; margin: 3rem auto; padding: 0 1.5rem; color: #1a1a1a; }
    h1 { font-size: 1.4rem; }
    p.lead { color: #555; }
    ul { padding-left: 1.1rem; }
    li { margin: 0.6rem 0; }
    a { color: #0b5fff; text-decoration: none; }
    a:hover { text-decoration: underline; }
    code { background: #f2f2f2; padding: 0.15rem 0.35rem; border-radius: 3px; font-size: 0.9em; }
    .tag { display: inline-block; font-size: 0.75rem; color: #666; border: 1px solid #ddd; border-radius: 3px; padding: 0.05rem 0.4rem; margin-left: 0.4rem; }
  </style>
</head>
<body>
  <h1>group-mapping-jit-config</h1>
  <p class="lead">System of record for group_dept_role_mappings, group_tenant_role_mappings, and group_dept_mappings. Stores no memberships, makes no authorization decisions, publishes zero events.</p>
  <ul>
    <li><a href="/swagger/index.html">Swagger UI</a><span class="tag">REST — try it out</span><br>Interactive docs for GM-1..GM-6 and GM-I1, generated from handler annotations — the only REST API doc surface.</li>
    <li><a href="/asyncapi">Event catalog</a><span class="tag">Events — browsable</span><br>Interactive catalog of the one event this service ever consumes (<code>TenantMembershipsPurged</code>). This service publishes nothing.</li>
    <li><a href="/asyncapi.yaml">/asyncapi.yaml</a><span class="tag">Events — raw spec</span><br>The underlying AsyncAPI 3.0 spec, as YAML.</li>
  </ul>
</body>
</html>
`

// serveDocsLandingPage links to every doc surface this service exposes.
func serveDocsLandingPage(c *gin.Context) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(docsLandingPageHTML))
}
