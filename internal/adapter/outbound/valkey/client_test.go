package valkey_test

import (
	"testing"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/valkey"
)

func TestNewClient(t *testing.T) {
	client := valkey.NewClient(valkey.ClientConfig{Addr: "localhost:6379", Password: "secret", DB: 2})
	if client == nil {
		t.Fatal("expected a non-nil client")
	}
	opts := client.Options()
	if opts.Addr != "localhost:6379" || opts.Password != "secret" || opts.DB != 2 {
		t.Fatalf("expected config to be applied verbatim, got %+v", opts)
	}
}
