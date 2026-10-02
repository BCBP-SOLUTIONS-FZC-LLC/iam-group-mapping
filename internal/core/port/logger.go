package port

// Logger is the structured logging port this service funnels every log
// line through: HTTP middleware (via platform-gincommon's
// ObservabilityMiddlewares), core services, the SQS consumer, and the
// catalogclient outbound adapter all end up writing through the same
// sink. It matches platform-gincommon's own port.Logger shape exactly
// (Debug/Info/Warn/Error(msg, fields)), and platform-events' consumer
// Logger shape too, so the single Zap-backed logger built once via
// platform-gincommon's logger.NewLogger (cmd/group-mapping/main.go)
// satisfies all three directly — no adapter needed at any of those
// boundaries. The slog-style wrapper call sites use is
// observability.SlogStyleLogger (it attaches trace IDs, which needs the
// tracing facade).
type Logger interface {
	Debug(msg string, fields map[string]any)
	Info(msg string, fields map[string]any)
	Warn(msg string, fields map[string]any)
	Error(msg string, fields map[string]any)
}
