package catalogclient_test

import (
	"os"
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// TestMain initializes gincommon's metrics identity, which
// observability.NewMetricsOn needs: gincommon refuses to build collectors
// before it.
func TestMain(m *testing.M) {
	observability.InitForTest()
	os.Exit(m.Run())
}
