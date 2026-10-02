package main

import (
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// Traces must carry the same identity as the metrics: the domain and the
// normalized environment come from code, not from APP_ENV or
// OBSERVABILITY_DOMAIN, which gincommon would otherwise read raw.
func TestTracingConfig_RepeatsMetricsIdentity(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	t.Setenv("OBSERVABILITY_DOMAIN", "billing")

	cfg := gincommonConfig(nil, contractEnvironment)
	tc := tracingConfig(cfg, nil)

	if tc.ServiceName != cfg.ServiceName || tc.ServiceName == "" {
		t.Errorf("ServiceName = %q, want %q", tc.ServiceName, cfg.ServiceName)
	}
	if tc.BuildVersion != cfg.BuildVersion {
		t.Errorf("BuildVersion = %q, want %q", tc.BuildVersion, cfg.BuildVersion)
	}
	if tc.Domain != observability.Domain {
		t.Errorf("Domain = %q, want %q", tc.Domain, observability.Domain)
	}
	if want := observability.NormalizeEnvironment(contractEnvironment); tc.Environment != want {
		t.Errorf("Environment = %q, want %q", tc.Environment, want)
	}
}
