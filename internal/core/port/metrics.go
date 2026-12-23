package port

// Cache key labels reported on the iam_group_mapping_cache_hit_ratio gauge via
// MetricsRecorder.RecordCacheHit. Intentionally duplicated (same literal
// values) in internal/observability: outbound adapters like catalogclient
// aren't allowed to import observability directly, so this package holds
// its own copy for them to reference.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
	// CacheKeyRoles is the gm:roles:{tenant} cache region (ADR-0009).
	// Duplicated from internal/observability for the same reason as above.
	CacheKeyRoles = "gm:roles"
)

// MetricsRecorder is the outbound port for recording cache hit/miss
// outcomes and catalog HTTP call latency, implemented by
// internal/observability.Metrics. It exists so that outbound adapters
// (e.g. catalogclient) can report metrics without depending on the
// observability package directly, which the architecture reserves for the
// service and inbound-adapter layers.
type MetricsRecorder interface {
	RecordCacheHit(key string, hit bool)
	// RecordCatalogRequest records one CAT-I1 fetchDepartments call duration
	// (in seconds) and whether it succeeded. Feeds
	// iam_group_mapping_catalog_request_seconds{outcome}.
	RecordCatalogRequest(durationSecs float64, success bool)
	// RecordRolesCatalogRequest records one CAT-I3 /api/v1/internal/roles call
	// duration and outcome. Feeds
	// iam_group_mapping_roles_catalog_request_seconds{outcome} (ADR-0009).
	RecordRolesCatalogRequest(durationSecs float64, success bool)
}
