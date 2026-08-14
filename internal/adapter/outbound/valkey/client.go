// Package valkey implements internal/core/port.Cache against Valkey (a
// Redis-protocol-compatible store) via go-redis/v9, using the Cache-Aside
// pattern for both cache regions described in the LLD: the Catalog
// Service's department list (gm:departments, 600s TTL) and each tenant's
// full mapping snapshot (gm:mappings:{tenant}:local, 120s TTL).
package valkey

import "github.com/redis/go-redis/v9"

// ClientConfig configures the underlying Valkey/Redis client.
type ClientConfig struct {
	Addr     string
	Password string
	DB       int
}

// NewClient builds a go-redis client from cfg.
func NewClient(cfg ClientConfig) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})
}
