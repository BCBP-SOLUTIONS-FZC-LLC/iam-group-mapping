package http_test

import (
	"os"
	"testing"
)

// TestMain drops any APP_NAME inherited from the developer's .env (which the
// Makefile exports). NewRouter derives the service name, and so gincommon's
// required Tier 3 prefix, from it: a stale value such as the pre-standard
// group-mapping-jit-config would make gincommon refuse every
// iam_group_mapping_* collector. Tests that need a name set it with
// t.Setenv.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("APP_NAME")
	os.Exit(m.Run())
}
