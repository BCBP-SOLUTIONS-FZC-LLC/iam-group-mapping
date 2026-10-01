package port

// Cache key labels reported on the iam_group_mapping_cache_hit_ratio gauge via
// MetricsRecorder.RecordCacheHit. Intentionally duplicated (same literal
// values) in internal/observability: outbound adapters like catalogclient
// aren't allowed to import observability directly, so this package holds
// its own copy for them to reference.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
)

// MetricsRecorder is the outbound port for recording cache hit/miss
// outcomes, implemented by internal/observability.Metrics. It exists so
// that outbound adapters (e.g. catalogclient, which records its own
// gm:departments cache-aside outcomes) can report metrics without
// depending on the observability package directly, which the architecture
// reserves for the service and inbound-adapter layers.
type MetricsRecorder interface {
	RecordCacheHit(key string, hit bool)
}
