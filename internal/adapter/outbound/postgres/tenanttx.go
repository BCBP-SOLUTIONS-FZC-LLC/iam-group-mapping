package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/domain"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// withTenantTx runs fn inside a single PostgreSQL transaction with
// app.tenant_id bound, transaction-locally, to tenantID via platform-pgcommon's
// RLS GUC injection (see cmd/group-mapping/main.go's PGBouncerMode:true pool
// config, which forces transaction-local — not session-level — GUC binding on
// every RunInTx call; this is the invariant TestRLS_NoGUCLeakageAcrossPooledConnection
// depends on). This is the ONLY sanctioned way for this codebase's
// repositories to execute tenant-scoped statements.
func withTenantTx(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	ctx = pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantID.String()})
	return pgcommon.RunInTx(ctx, pool, pgx.TxOptions{}, fn)
}
