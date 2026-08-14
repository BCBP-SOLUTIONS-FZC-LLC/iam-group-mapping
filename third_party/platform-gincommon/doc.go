// Package gincommon provides shared Gin HTTP adapter primitives used across
// the organization's backend services: request-context propagation
// (trace id, request id, tenant id, user id, roles), role-based access
// control middleware, structured request logging via slog, panic recovery,
// and a standard JSON error envelope.
//
// This is a locally vendored stand-in for the organization's internal
// platform-gincommon module, mirroring its public API so that services can
// be built and tested without access to the private module registry.
package gincommon
