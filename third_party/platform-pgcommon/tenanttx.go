package pgcommon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WithTenantTx runs fn inside a single PostgreSQL transaction with
// app.tenant_id bound, transaction-locally, to tenantID. If tenantID is
// empty the GUC is left unset, which combined with FORCE ROW LEVEL SECURITY
// and a fail-closed policy causes every tenant-scoped statement to see zero
// rows rather than another tenant's rows.
//
// The transaction is committed if fn returns nil, and rolled back
// otherwise. This is the ONLY sanctioned way for this codebase's
// repositories to execute tenant-scoped statements.
func WithTenantTx(ctx context.Context, pool *Pool, tenantID string, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := pool.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pgcommon: begin tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if tenantID != "" {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
			return fmt.Errorf("pgcommon: bind tenant guc: %w", err)
		}
	}

	if err := fn(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pgcommon: commit tx: %w", err)
	}
	return nil
}
