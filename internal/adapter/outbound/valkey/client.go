// Package valkey implements internal/core/port.Cache against Valkey (a
// Redis-protocol-compatible store) via go-redis/v9, using the Cache-Aside
// pattern for both cache regions described in the LLD: the Catalog
// Service's department list (gm:departments, 600s TTL) and each tenant's
// full mapping snapshot (gm:mappings:{tenant}:local, 120s TTL).
package valkey

import (
	"crypto/tls"
	"time"

	"github.com/redis/go-redis/v9"
)

// ClientConfig configures the underlying Valkey/Redis client.
type ClientConfig struct {
	Addr     string
	Username string // ACL user (ElastiCache RBAC); empty for the default user
	Password string
	DB       int
	// TLS enables in-transit encryption, required by ElastiCache clusters
	// with transit encryption on. Server certificates are verified against
	// the system roots, with the server name taken from Addr.
	TLS bool
}

// NewClient builds a go-redis client from cfg. Timeouts are explicit so a
// hung Valkey cannot hold a request for go-redis' longer defaults — every
// cache path falls back to Postgres on error, so failing fast is always
// the better outcome.
func NewClient(cfg ClientConfig) *redis.Client {
	opts := &redis.Options{
		Addr:         cfg.Addr,
		Username:     cfg.Username,
		Password:     cfg.Password,
		DB:           cfg.DB,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
	}
	if cfg.TLS {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return redis.NewClient(opts)
}
