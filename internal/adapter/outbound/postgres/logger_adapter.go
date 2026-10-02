package postgres

import (
	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/domain"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// LoggerAdapter implements platform-pgcommon's pkg/domain.Logger
// (Debug/Info/Warn/Error(msg, ...domain.Field)) on top of this service's
// own port.Logger, so pgcommon's slow-query logging (Config.Logger) and
// migration output (migrate.Runner.Logger) reach this service's
// gincommon-backed sink (see cmd/group-mapping/main.go), matching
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
