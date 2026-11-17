package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// emittedEntries names every entry type this service emits as a constant
// audit.Entry literal. buildEntry sets EntryType from a variable, which
// platform-audit's audittypecheck cannot see; this table is what
// `make audit-typecheck` checks against Audit Log's taxonomy and the
// producer restrictions (-source-service iam-group-mapping).
var emittedEntries = []audit.Entry{
	{EntryType: port.AuditEntryDeptRolesChanged, SourceService: "iam-group-mapping"},
	{EntryType: port.AuditEntryDeptsChanged, SourceService: "iam-group-mapping"},
	{EntryType: port.AuditEntryTenantRolesChanged, SourceService: "iam-group-mapping"},
	{EntryType: port.AuditEntryPurged, SourceService: "iam-group-mapping"},
}

// TestAuditEntryTypes_AreComplete: every AuditEntry* constant declared in
// internal/core/port/audit.go is in port.AuditEntryTypes (which
// audittest.RequireKnownTypes checks) and in emittedEntries (which
// audittypecheck checks), so a new type cannot skip either check.
func TestAuditEntryTypes_AreComplete(t *testing.T) {
	declared := declaredEntryTypeConsts(t)
	if len(declared) == 0 {
		t.Fatal("no AuditEntry* constants found in internal/core/port/audit.go")
	}
	var inTable []string
	for _, e := range emittedEntries {
		inTable = append(inTable, e.EntryType)
	}
	for name, value := range declared {
		if !slices.Contains(port.AuditEntryTypes, value) {
			t.Errorf("port.%s (%q) is missing from port.AuditEntryTypes", name, value)
		}
		if !slices.Contains(inTable, value) {
			t.Errorf("port.%s (%q) is missing from emittedEntries", name, value)
		}
	}
	if len(port.AuditEntryTypes) != len(declared) {
		t.Errorf("port.AuditEntryTypes has %d entries, %d AuditEntry* constants are declared", len(port.AuditEntryTypes), len(declared))
	}
}

// declaredEntryTypeConsts parses port/audit.go for its AuditEntry* string
// constants (name → value).
func declaredEntryTypeConsts(t *testing.T) map[string]string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "core", "port", "audit.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := map[string]string{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "AuditEntry") || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					out[name.Name] = strings.Trim(lit.Value, "\"`")
				}
			}
		}
	}
	return out
}
