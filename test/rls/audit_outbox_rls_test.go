//go:build rls

package rls

// RLS on platform-audit's outbox (pending_audit_entries, 0002_audit_outbox),
// tested with raw SQL: Enqueue swallows SQLSTATE 42501 and class 23 so a
// broken WITH CHECK would never fail a write, and the drainer role's reach
// must be the outbox and nothing else.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
)

const insertOutboxSQL = `INSERT INTO pending_audit_entries (tenant_id, idempotency_key, entry) VALUES ($1, $2, '{}'::jsonb)`

func bindTenant(ctx context.Context, tx pgcommon.Tx, tenantID string) error {
	_, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID)
	return err
}

func outboxCount(ctx context.Context, tx pgcommon.Tx) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM pending_audit_entries`).Scan(&n)
	return n, err
}

func seedOutbox(ctx context.Context, t *testing.T, tenantID uuid.UUID) {
	t.Helper()
	if err := pgcommon.RunInTx(ctx, adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		_, err := tx.Exec(ctx, insertOutboxSQL, tenantID, uuid.NewString())
		return err
	}); err != nil {
		t.Fatalf("seed outbox: %v", err)
	}
}

func TestRLS_Outbox_CrossTenantInsertDenied(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t)
	tenantA, tenantB := uuid.New(), uuid.New()
	err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := bindTenant(ctx, tx, tenantA.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertOutboxSQL, tenantB, uuid.NewString())
		return err
	})
	if pgcommon.SQLState(err) != "42501" {
		t.Fatalf("an insert for another tenant must fail WITH CHECK (42501), got %v", err)
	}
	// Its own tenant is accepted.
	if err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := bindTenant(ctx, tx, tenantA.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertOutboxSQL, tenantA, uuid.NewString())
		return err
	}); err != nil {
		t.Fatalf("an insert for the bound tenant must pass: %v", err)
	}
}

func TestRLS_Outbox_MissingGUCFailsClosed(t *testing.T) {
	ctx := context.Background()
	seedOutbox(ctx, t, uuid.New())
	pool := newAppPool(ctx, t)
	for name, bind := range map[string]func(context.Context, pgcommon.Tx) error{
		"never set": func(context.Context, pgcommon.Tx) error { return nil },
		"empty":     func(ctx context.Context, tx pgcommon.Tx) error { return bindTenant(ctx, tx, "") },
	} {
		err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
			if err := bind(ctx, tx); err != nil {
				return err
			}
			n, err := outboxCount(ctx, tx)
			if err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("%s GUC: sees %d outbox rows", name, n)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s GUC: %v", name, err)
		}
		err = pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
			if bindErr := bind(ctx, tx); bindErr != nil {
				return bindErr
			}
			_, execErr := tx.Exec(ctx, insertOutboxSQL, uuid.New(), uuid.NewString())
			return execErr
		})
		if pgcommon.SQLState(err) != "42501" {
			t.Fatalf("%s GUC: insert must fail (42501), got %v", name, err)
		}
	}
}

func TestRLS_Outbox_NoGUCLeakageAcrossPooledConnection(t *testing.T) {
	ctx := context.Background()
	pool := newAppPool(ctx, t) // one connection: tx2 reuses tx1's
	tenantA := uuid.New()
	if err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := bindTenant(ctx, tx, tenantA.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertOutboxSQL, tenantA, uuid.NewString())
		return err
	}); err != nil {
		t.Fatalf("tx1: %v", err)
	}
	if err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		n, err := outboxCount(ctx, tx)
		if err == nil && n != 0 {
			t.Errorf("tx2 without a GUC sees %d outbox rows: the tenant GUC leaked", n)
		}
		return err
	}); err != nil {
		t.Fatalf("tx2: %v", err)
	}
}

func TestRLS_Drainer_ReachesOnlyTheOutbox(t *testing.T) {
	ctx := context.Background()
	tenantA, tenantB := uuid.New(), uuid.New()
	seedOutbox(ctx, t, tenantA)
	seedOutbox(ctx, t, tenantB)
	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: drainerDSN, MaxConns: 1, PGBouncerMode: true})
	if err != nil {
		t.Fatalf("drainer pool: %v", err)
	}
	defer pool.Close()

	// The outbox: every tenant's rows, without any GUC.
	if err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pending_audit_entries WHERE tenant_id IN ($1, $2)`, tenantA, tenantB).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			t.Errorf("the drainer must see every tenant's outbox rows, saw %d of 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Everything else: permission denied, with or without a tenant GUC.
	for _, table := range []string{"group_dept_role_mappings", "group_tenant_role_mappings", "group_dept_mappings", "processed_events"} {
		for _, stmt := range []string{
			`SELECT 1 FROM ` + table + ` LIMIT 1`,
			`DELETE FROM ` + table,
			`UPDATE ` + table + ` SET tenant_id = tenant_id`,
		} {
			if table == "processed_events" && stmt[0] == 'U' {
				continue // processed_events has no tenant_id
			}
			for _, guc := range []string{"", tenantA.String()} {
				err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
					if guc != "" {
						if err := bindTenant(ctx, tx, guc); err != nil {
							return err
						}
					}
					_, err := tx.Exec(ctx, stmt)
					return err
				})
				if pgcommon.SQLState(err) != "42501" {
					t.Errorf("drainer %q (guc %q): expected permission denied, got %v", stmt, guc, err)
				}
			}
		}
	}
}

func TestRLS_AppAndDrainerRolesAreUnrelated(t *testing.T) {
	ctx := context.Background()
	var appInDrainer, drainerInApp bool
	if err := pgcommon.RunInTx(ctx, adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		return tx.QueryRow(ctx, `SELECT pg_has_role('group_mapping_app', 'group_mapping_audit_drainer', 'MEMBER'),
		                                pg_has_role('group_mapping_audit_drainer', 'group_mapping_app', 'MEMBER')`).Scan(&appInDrainer, &drainerInApp)
	}); err != nil {
		t.Fatal(err)
	}
	if appInDrainer || drainerInApp {
		t.Fatalf("app in drainer: %v, drainer in app: %v — neither may hold the other", appInDrainer, drainerInApp)
	}
}
