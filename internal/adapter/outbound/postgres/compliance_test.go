package postgres_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDatabaseRoutingCompliance walks every production .go file under
// internal/ and cmd/ and fails if any imports a package that bypasses
// platform-pgcommon. golangci-lint's depguard rules (database-through-pgcommon
// and database-through-pgcommon-tests in .golangci.yml) enforce this at lint
// time; this test closes the loop at unit-test time so a linter-config change
// never silently creates a bypass.
//
// Allowed in tests: pgconn and puddle (for building driver-error fixtures in
// wrapConnErr tests). Everything else must go through pgcommon.
func TestDatabaseRoutingCompliance(t *testing.T) {
	// Packages forbidden in ALL production .go files.
	forbiddenProduction := []string{
		"github.com/jackc/pgx",
		"github.com/jackc/pgxpool",
		"github.com/jackc/pgconn",
		"github.com/jackc/pgerrcode",
		"github.com/jackc/puddle",
		"database/sql",
	}
	// Additional packages forbidden even in test files (on top of the
	// production list, minus pgconn/puddle which are permitted for fixtures).
	forbiddenTests := []string{
		"github.com/jackc/pgx/v5$",        // use pgcommon.NewPool / pgcommon.Tx
		"github.com/jackc/pgx/v5/pgxpool", // use pgcommon.Pool
		"github.com/jackc/pgerrcode",
		"database/sql",
	}

	root := filepath.Join("..", "..", "..", "..", "..")
	fset := token.NewFileSet()

	_ = fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if !strings.HasPrefix(path, "internal/") && !strings.HasPrefix(path, "cmd/") {
			return nil
		}
		if strings.HasPrefix(path, "vendor/") {
			return nil
		}

		isTest := strings.HasSuffix(path, "_test.go")

		full := filepath.Join(root, path)
		f, parseErr := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
		if parseErr != nil {
			return nil
		}

		forbidden := forbiddenProduction
		if isTest {
			forbidden = forbiddenTests
		}

		for _, imp := range f.Imports {
			if imp.Path == nil {
				continue
			}
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				// Strip trailing anchor ($) used in golangci patterns.
				bad = strings.TrimSuffix(bad, "$")
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					t.Errorf(
						"%s: imports %q directly — all database access MUST go through platform-pgcommon "+
							"(pgcommon.Pool, pgcommon.Tx, pgcommon.Rows, pgcommon.RunInTx, pgcommon.Is*, pgcommon.ConfigFromEnv); "+
							"see .golangci.yml rules database-through-pgcommon / database-through-pgcommon-tests",
						path, importPath,
					)
				}
			}
		}
		return nil
	})
}

// TestWithTenantTxIsOnlySanctionedPath documents that withTenantTx is the
// single gateway through which all tenant-scoped SQL executes. It verifies
// that the package-internal helper is the only place pgcommon.WithGUCSet and
// pgcommon.RunInTxWithRetryOpts are called, so no repository can bypass the
// RLS GUC injection or the retry policy by calling RunInTx directly.
//
// This is a documentation test: if withTenantTx is ever refactored, this
// test reminds the author to verify the invariant still holds.
func TestWithTenantTxIsOnlySanctionedPath(t *testing.T) {
	// Walk this package's own source files and count direct calls to
	// RunInTxWithRetryOpts / WithGUCSet. Both MUST appear exactly once
	// each: inside withTenantTx only.
	src := "."
	const wantRetry = 1 // withTenantTx calls RunInTxWithRetryOpts once
	const wantGUC = 1   // withTenantTx calls pgcommon.WithGUCSet once

	retryCount, gucCount := 0, 0
	_ = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		text := string(raw)
		retryCount += strings.Count(text, "RunInTxWithRetryOpts(")
		gucCount += strings.Count(text, "WithGUCSet(")
		return nil
	})

	if retryCount != wantRetry {
		t.Errorf("RunInTxWithRetryOpts called %d time(s), want exactly %d (only inside withTenantTx)", retryCount, wantRetry)
	}
	if gucCount != wantGUC {
		t.Errorf("pgcommon.WithGUCSet called %d time(s), want exactly %d (only inside withTenantTx)", gucCount, wantGUC)
	}
}
