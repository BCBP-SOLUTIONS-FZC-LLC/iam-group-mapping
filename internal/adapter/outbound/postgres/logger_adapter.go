package postgres

import (
	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/domain"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
)

// LoggerAdapter implements platform-pgcommon's pkg/domain.Logger
// (Debug/Info/Warn/Error(msg, ...domain.Field)) on top of this service's
// own port.Logger. Before pgcommon v1.2.0, Config.Logger and
// migrate.Runner.Logger were typed against pgcommon's unexported internal
// port.Logger — whose methods took a struct from an internal package —
// making them structurally impossible for any external module to
// implement. v1.2.0 retyped those fields against the public domain.Logger,
// so pgcommon's slow-query logging and migration log output can now be
// routed into this service's own gincommon-backed sink (see
// cmd/group-mapping/main.go) instead of going nowhere, matching
// iam-user-profile's and iam-org-membership's own LoggerAdapter.
type LoggerAdapter struct {
	log port.Logger
}

var _ pgdomain.Logger = LoggerAdapter{}

// NewLoggerAdapter wraps log as a pgcommon domain.Logger.
func NewLoggerAdapter(log port.Logger) LoggerAdapter {
	return LoggerAdapter{log: log}
}

// Debug logs at debug level, converting pgcommon's Field slice to this
// service's map[string]any shape.
func (a LoggerAdapter) Debug(msg string, fields ...pgdomain.Field) {
	a.log.Debug(msg, fieldMap(fields))
}

// Info logs at info level, converting pgcommon's Field slice to this
// service's map[string]any shape.
func (a LoggerAdapter) Info(msg string, fields ...pgdomain.Field) { a.log.Info(msg, fieldMap(fields)) }

// Warn logs at warn level, converting pgcommon's Field slice to this
// service's map[string]any shape.
func (a LoggerAdapter) Warn(msg string, fields ...pgdomain.Field) { a.log.Warn(msg, fieldMap(fields)) }

// Error logs at error level, converting pgcommon's Field slice to this
// service's map[string]any shape.
func (a LoggerAdapter) Error(msg string, fields ...pgdomain.Field) {
	a.log.Error(msg, fieldMap(fields))
}

func fieldMap(fields []pgdomain.Field) map[string]any {
	m := make(map[string]any, len(fields))
	for _, f := range fields {
		m[f.Key] = f.Value
	}
	return m
}
