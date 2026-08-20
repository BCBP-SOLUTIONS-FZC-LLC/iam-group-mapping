// Package api embeds this service's machine-readable event contract so the
// running binary can serve it (GET /asyncapi, GET /asyncapi.yaml — see
// internal/adapter/inbound/http/handler_docs.go and asyncapi_catalog.go)
// without depending on the source tree being present at runtime.
// Dockerfile's final stage copies only the compiled binary into the
// distroless image, not the repo, so a disk-read-relative-path approach
// would 404/500 in that image; embedding avoids the problem entirely and
// needs no Dockerfile change. Mirrors iam-tender-acl's api/embed.go
// pattern: one hand-maintained source-of-truth file, embedded exactly
// once here, imported by whatever HTTP handler needs to serve it — not a
// second copy hand-synced into internal/adapter/inbound/http/ via `make
// docs-sync` (this repo's own former approach; retired by this change,
// see CHANGELOG.md).
package api

import _ "embed"

// AsyncAPISpec is the verbatim contents of asyncapi.yaml, embedded at
// compile time.
//
//go:embed asyncapi.yaml
var AsyncAPISpec []byte
