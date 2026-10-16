package observability

import (
	"context"
	"fmt"
	"os"
	"sync"

	gincommonlogger "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/logger"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// Every log line this service writes goes through platform-gincommon's
// Zap-backed logger (pkg/logger.NewLogger): the one built in main() and
// passed down as a port.Logger, or — when a component was never handed one
// (tests, an early startup failure) — the same gincommon logger built here
// on first use. Nothing in this service writes through log/slog, the log
// package or Zap directly (golangci depguard enforces it outside this
// package).

var (
	fallbackOnce sync.Once
	fallback     port.Logger
)

// FallbackLogger returns a gincommon logger, built once, for code paths that
// have no injected port.Logger (and main()'s fatal exit). It is built the
// way main builds the service logger — from ENVIRONMENT (default
// production), normalized — rather than with gincommon's logger.Default,
// which reads APP_ENV / ENVIRONMENT raw and so gives ENVIRONMENT=development
// production logging. If gincommon cannot build one, log lines are dropped
// rather than written through a second logging stack.
func FallbackLogger() port.Logger {
	fallbackOnce.Do(func() {
		env := os.Getenv("ENVIRONMENT")
		if env == "" {
			env = "production"
		}
		l, err := gincommonlogger.NewLogger(NormalizeEnvironment(env))
		if err != nil {
			fallback = nopLogger{}
			return
		}
		fallback = l
	})
	return fallback
}

type nopLogger struct{}

func (nopLogger) Debug(string, map[string]any) {}
func (nopLogger) Info(string, map[string]any)  {}
func (nopLogger) Warn(string, map[string]any)  {}
func (nopLogger) Error(string, map[string]any) {}

// ReportFatal writes a process-ending error through gincommon's logger —
// used by main() when run() fails, possibly before its own logger exists —
// and falls back to stderr only if no gincommon logger could be built.
func ReportFatal(msg string, err error) {
	l := FallbackLogger()
	if _, dropped := l.(nopLogger); dropped {
		fmt.Fprintf(os.Stderr, "%s: %v\n", msg, err)
		return
	}
	l.Error(msg, map[string]any{"error": err.Error()})
	if s, ok := l.(interface{ Sync() error }); ok {
		_ = s.Sync() //nolint:errcheck // best-effort flush before exit
	}
}

// SlogStyleLogger adapts a port.Logger to slog-style call conventions —
// the plain (msg, "key", val, ...) and *Context (ctx, msg, "key", val, ...)
// variants. The *Context variants also attach the request's trace_id (from
// gincommon's TracerProvider span in ctx) as a field, since port.Logger
// itself is context-free.
//
// The zero value is safe: it writes through FallbackLogger (gincommon),
// never through log/slog.
type SlogStyleLogger struct {
	log port.Logger
}

// NewSlogStyleLogger wraps log for slog-style call sites. A nil log
// behaves like the zero value (gincommon FallbackLogger).
func NewSlogStyleLogger(log port.Logger) SlogStyleLogger {
	return SlogStyleLogger{log: log}
}

type level int

const (
	levelDebug level = iota
	levelInfo
	levelWarn
	levelError
)

// Debug logs at debug level with slog-style alternating key/value args.
func (s SlogStyleLogger) Debug(msg string, args ...any) {
	s.emit(context.Background(), levelDebug, msg, args, false)
}

// Info logs at info level with slog-style alternating key/value args.
func (s SlogStyleLogger) Info(msg string, args ...any) {
	s.emit(context.Background(), levelInfo, msg, args, false)
}

// Warn logs at warn level with slog-style alternating key/value args.
func (s SlogStyleLogger) Warn(msg string, args ...any) {
	s.emit(context.Background(), levelWarn, msg, args, false)
}

// Error logs at error level with slog-style alternating key/value args.
func (s SlogStyleLogger) Error(msg string, args ...any) {
	s.emit(context.Background(), levelError, msg, args, false)
}

// DebugContext is Debug, plus the ctx's trace_id as an extra field.
func (s SlogStyleLogger) DebugContext(ctx context.Context, msg string, args ...any) {
	s.emit(ctx, levelDebug, msg, args, true)
}

// InfoContext is Info, plus the ctx's trace_id as an extra field.
func (s SlogStyleLogger) InfoContext(ctx context.Context, msg string, args ...any) {
	s.emit(ctx, levelInfo, msg, args, true)
}

// WarnContext is Warn, plus the ctx's trace_id as an extra field.
func (s SlogStyleLogger) WarnContext(ctx context.Context, msg string, args ...any) {
	s.emit(ctx, levelWarn, msg, args, true)
}

// ErrorContext is Error, plus the ctx's trace_id as an extra field.
func (s SlogStyleLogger) ErrorContext(ctx context.Context, msg string, args ...any) {
	s.emit(ctx, levelError, msg, args, true)
}

func (s SlogStyleLogger) emit(ctx context.Context, lvl level, msg string, args []any, withCtx bool) {
	fields := kvToFields(args)
	if withCtx {
		if id := TraceID(ctx); id != "" {
			fields[LogFieldTraceID] = id
		}
	}
	log := s.log
	if log == nil {
		log = FallbackLogger()
	}
	switch lvl {
	case levelDebug:
		log.Debug(msg, fields)
	case levelInfo:
		log.Info(msg, fields)
	case levelWarn:
		log.Warn(msg, fields)
	default:
		log.Error(msg, fields)
	}
}

// kvToFields pairs alternating string-key/value slog-style args into a
// map. A trailing unpaired argument, or one whose key isn't a string, is
// dropped rather than panicking.
func kvToFields(args []any) map[string]any {
	fields := make(map[string]any, len(args)/2+1)
	for i := 0; i+1 < len(args); i += 2 {
		if key, ok := args[i].(string); ok {
			fields[key] = args[i+1]
		}
	}
	return fields
}
