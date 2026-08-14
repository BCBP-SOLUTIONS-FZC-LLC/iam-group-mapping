package pgcommon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Config configures the pgx connection pool.
type Config struct {
	// DSN is the PostgreSQL connection string for the runtime application
	// role. This role MUST NOT have BYPASSRLS.
	DSN string

	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
	MaxConnIdleTime time.Duration
}

// Pool wraps a pgxpool.Pool. All tenant-scoped access must go through
// WithTenantTx rather than Acquire/Exec directly, so that RLS is never
// bypassed by an un-scoped connection.
type Pool struct {
	pool *pgxpool.Pool
}

// NewPool builds a pgx connection pool from cfg.
func NewPool(ctx context.Context, cfg Config) (*Pool, error) {
	pgxCfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("pgcommon: parse dsn: %w", err)
	}
	if cfg.MaxConns > 0 {
		pgxCfg.MaxConns = cfg.MaxConns
	}
	if cfg.MinConns > 0 {
		pgxCfg.MinConns = cfg.MinConns
	}
	if cfg.MaxConnLifetime > 0 {
		pgxCfg.MaxConnLifetime = cfg.MaxConnLifetime
	}
	if cfg.MaxConnIdleTime > 0 {
		pgxCfg.MaxConnIdleTime = cfg.MaxConnIdleTime
	}

	pool, err := pgxpool.NewWithConfig(ctx, pgxCfg)
	if err != nil {
		return nil, fmt.Errorf("pgcommon: create pool: %w", err)
	}
	return &Pool{pool: pool}, nil
}

// Raw returns the underlying pgxpool.Pool for adapters that need direct
// access (e.g. to run a read-only, tenant-scoped query builder). Callers
// must still bind app.tenant_id themselves via WithTenantTx semantics for
// any tenant-scoped statement.
func (p *Pool) Raw() *pgxpool.Pool { return p.pool }

// Ping verifies connectivity, for use by readiness probes.
func (p *Pool) Ping(ctx context.Context) error {
	return p.pool.Ping(ctx)
}

// Close releases all pooled connections.
func (p *Pool) Close() {
	p.pool.Close()
}
