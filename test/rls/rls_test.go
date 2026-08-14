//go:build rls

package rls

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func seedDeptMapping(ctx context.Context, t *testing.T, tenantID uuid.UUID, groupName string, departmentID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := adminDB.QueryRow(ctx,
		`INSERT INTO group_dept_mappings (tenant_id, keycloak_group_name, department_id) VALUES ($1, $2, $3) RETURNING id`,
		tenantID, groupName, departmentID,
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed dept mapping as admin: %v", err)
	}
	return id
}

// Case 1: missing tenant GUC => zero rows (fail closed).
func TestRLS_MissingTenantGUC_ReturnsZeroRows(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t)
	tenantID := uuid.New()
	seedDeptMapping(ctx, t, tenantID, "eng", uuid.New())

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	// Deliberately do NOT bind app.tenant_id for this transaction.
	rows, err := tx.Query(ctx, `SELECT id FROM group_dept_mappings WHERE tenant_id = $1`, tenantID)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 rows with no tenant GUC bound, got %d", count)
	}
}

// Case 2: cross-tenant read denied, even when the query explicitly filters
// by the target tenant's id — RLS wins regardless of the WHERE clause.
func TestRLS_CrossTenantRead_Denied(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t)
	tenantA := uuid.New()
	tenantB := uuid.New()
	seedDeptMapping(ctx, t, tenantA, "eng", uuid.New())

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, bindErr := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantB.String()); bindErr != nil {
		t.Fatalf("bind guc: %v", bindErr)
	}

	rows, err := tx.Query(ctx, `SELECT id FROM group_dept_mappings WHERE tenant_id = $1`, tenantA)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		count++
	}
	if count != 0 {
		t.Fatalf("expected 0 rows reading tenant A's data while scoped to tenant B, got %d", count)
	}
}

// Case 3: cross-tenant write denied — inserting a row tagged for a
// different tenant than the bound GUC violates the WITH CHECK policy.
func TestRLS_CrossTenantWrite_Denied(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t)
	tenantA := uuid.New()
	tenantB := uuid.New()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, bindErr := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantB.String()); bindErr != nil {
		t.Fatalf("bind guc: %v", bindErr)
	}

	_, err = tx.Exec(ctx, `INSERT INTO group_dept_mappings (tenant_id, keycloak_group_name, department_id) VALUES ($1, 'x', $2)`, tenantA, uuid.New())
	if err == nil {
		t.Fatal("expected an insert scoped to a different tenant than the bound GUC to be rejected")
	}
}

// Case 4: cross-tenant update denied — a row belonging to tenant A is
// invisible to an UPDATE issued under tenant B's GUC, so it affects zero
// rows rather than silently modifying another tenant's data.
func TestRLS_CrossTenantUpdate_Denied(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t)
	tenantA := uuid.New()
	tenantB := uuid.New()
	originalDept := uuid.New()
	id := seedDeptMapping(ctx, t, tenantA, "eng", originalDept)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, bindErr := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantB.String()); bindErr != nil {
		t.Fatalf("bind guc: %v", bindErr)
	}

	tag, err := tx.Exec(ctx, `UPDATE group_dept_mappings SET department_id = $1 WHERE id = $2`, uuid.New(), id)
	if err != nil {
		// An outright policy rejection is an equally valid way for
		// Postgres to deny this; either outcome satisfies "denied".
		return
	}
	if tag.RowsAffected() != 0 {
		t.Fatalf("expected an update scoped to tenant B to affect 0 rows belonging to tenant A, affected %d", tag.RowsAffected())
	}

	// Confirm tenant A's row was genuinely untouched.
	var departmentID uuid.UUID
	if err := adminDB.QueryRow(ctx, `SELECT department_id FROM group_dept_mappings WHERE id = $1`, id).Scan(&departmentID); err != nil {
		t.Fatalf("verify row as admin: %v", err)
	}
	if departmentID != originalDept {
		t.Fatalf("expected tenant A's row to be unchanged, got department_id=%q", departmentID)
	}
}

// Case 5: no GUC leakage between two transactions that share the same
// pooled physical connection — the scenario PgBouncer's transaction
// pooling mode creates by handing one server connection to different
// client transactions in sequence.
func TestRLS_NoGUCLeakageAcrossPooledConnection(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t) // MaxConns=1 forces connection reuse below.
	tenantA := uuid.New()

	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	if _, bindErr := tx1.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantA.String()); bindErr != nil {
		t.Fatalf("bind guc in tx1: %v", bindErr)
	}

	var boundInTx1 string
	if scanErr := tx1.QueryRow(ctx, `SELECT current_setting('app.tenant_id', true)`).Scan(&boundInTx1); scanErr != nil {
		t.Fatalf("read guc in tx1: %v", scanErr)
	}
	if boundInTx1 != tenantA.String() {
		t.Fatalf("expected tx1 to see its own bound tenant, got %q", boundInTx1)
	}
	if commitErr := tx1.Commit(ctx); commitErr != nil {
		t.Fatalf("commit tx1: %v", commitErr)
	}

	// tx2 is a brand-new transaction that never calls set_config itself.
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer tx2.Rollback(ctx)

	// Postgres registers a session-level placeholder for a custom GUC the
	// first time it's ever referenced; once that has happened on this
	// connection, an un-bound transaction observes '' rather than a true
	// SQL NULL for the rest of the session. Both are "unset" — the only
	// leak that would matter is tx2 observing tenantA's actual value.
	var leaked *string
	if scanErr := tx2.QueryRow(ctx, `SELECT current_setting('app.tenant_id', true)`).Scan(&leaked); scanErr != nil {
		t.Fatalf("read guc in tx2: %v", scanErr)
	}
	if leaked != nil && *leaked == tenantA.String() {
		t.Fatalf("app.tenant_id leaked from tx1 into tx2: got %q", *leaked)
	}
	if leaked != nil && *leaked != "" {
		t.Fatalf("expected tx2's app.tenant_id to be unset (nil or empty), got %q", *leaked)
	}

	// And the RLS policy itself must still fail closed for tx2: it must
	// not see tenant A's row despite the connection having just carried
	// tenant A's transaction.
	rows, err := tx2.Query(ctx, `SELECT id FROM group_dept_mappings WHERE tenant_id = $1`, tenantA)
	if err != nil {
		t.Fatalf("query in tx2: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if count != 0 {
		t.Fatalf("expected tx2 to see 0 rows for tenant A despite connection reuse, got %d", count)
	}
}
