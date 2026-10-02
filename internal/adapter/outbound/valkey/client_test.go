package valkey_test

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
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

// TLS: true turns on in-transit encryption (ElastiCache transit
// encryption) with a TLS 1.2 floor; the default stays plaintext.
func TestNewClient_TLS(t *testing.T) {
	if opts := valkey.NewClient(valkey.ClientConfig{Addr: "localhost:6379"}).Options(); opts.TLSConfig != nil {
		t.Fatalf("expected no TLS by default, got %+v", opts.TLSConfig)
	}
	opts := valkey.NewClient(valkey.ClientConfig{Addr: "cache.example:6379", Username: "app", TLS: true}).Options()
	if opts.TLSConfig == nil || opts.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("expected a TLS 1.2+ config, got %+v", opts.TLSConfig)
	}
	if opts.Username != "app" {
		t.Fatalf("expected the ACL username applied, got %q", opts.Username)
	}
}

// A snapshot that cannot be encoded (a timestamp past year 9999 has no
// RFC 3339 form) fails before any Valkey round trip — the unreachable
// address here would otherwise surface as a dial error instead.
func TestSetMappings_MarshalErrorBeforeAnyIO(t *testing.T) {
	cache := valkey.NewCache(valkey.NewClient(valkey.ClientConfig{Addr: "127.0.0.1:1"}))
	snap := domain.NewGroupResolution()
	snap.DeptMappings = []domain.GroupDeptMapping{{Base: domain.Base{CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}}
	err := cache.SetMappings(context.Background(), uuid.New(), snap)
	if err == nil || !strings.Contains(err.Error(), "valkey: marshal gm:mappings:") {
		t.Fatalf("expected a marshal error, got %v", err)
	}
}
