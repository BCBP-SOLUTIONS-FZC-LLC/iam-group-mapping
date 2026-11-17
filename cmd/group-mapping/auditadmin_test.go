package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRunAuditAdmin_UsageErrors(t *testing.T) {
	op := uuid.NewString()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no command":          {nil, "usage: group-mapping audit-admin"},
		"unknown command":     {[]string{"purge"}, `unknown command "purge"`},
		"bad id":              {[]string{"list", "-id", "nope"}, `-id "nope" is not a UUID`},
		"bad failed-before":   {[]string{"list", "-failed-before", "yesterday"}, "-failed-before must be RFC 3339"},
		"missing operator":    {[]string{"requeue", "-reason", "x", "-entry-type", "t"}, "-operator must be your user UUID"},
		"nil operator":        {[]string{"discard", "-operator", uuid.Nil.String(), "-reason", "x", "-entry-type", "t"}, "-operator must be your user UUID"},
		"missing reason":      {[]string{"resolve", "-operator", op, "-entry-type", "t"}, "-reason is required"},
		"no selector":         {[]string{"requeue", "-operator", op, "-reason", "x"}, "refusing to change every parked row"},
		"no drainer DSN":      {[]string{"list"}, "AUDIT_DRAINER_DATABASE_URL is not set"},
		"no DSN for a change": {[]string{"requeue", "-operator", op, "-reason", "x", "-id", uuid.NewString()}, "AUDIT_DRAINER_DATABASE_URL is not set"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AUDIT_DRAINER_DATABASE_URL", "")
			var stdout, stderr bytes.Buffer
			if code := runAuditAdmin(context.Background(), tc.args, &stdout, &stderr); code != 2 {
				t.Fatalf("exit code %d, want 2 (stderr: %s)", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr %q does not contain %q", stderr.String(), tc.want)
			}
		})
	}
}

func TestAuditAdminFilter(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	f, err := auditAdminFilter(a.String()+", "+b.String(), "config.group_mapping.purged", "rejected", "2026-11-01T00:00:00Z")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.IDs) != 2 || f.IDs[0] != a || f.IDs[1] != b {
		t.Fatalf("ids = %v", f.IDs)
	}
	if f.EntryType != "config.group_mapping.purged" || f.LastOutcome != "rejected" || f.FailedBefore.IsZero() {
		t.Fatalf("filter = %+v", f)
	}
}
