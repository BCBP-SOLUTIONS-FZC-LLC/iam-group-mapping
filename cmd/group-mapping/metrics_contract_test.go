package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dto "github.com/prometheus/client_model/go"
	"gopkg.in/yaml.v3"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// The observability contract (Enterprise Platform Observability Standard):
// deploy/monitoring/metrics-inventory.yaml lists every family /metrics may
// serve, and deploy/monitoring/metrics-registry.yaml mirrors the platform's
// label vocabulary. .github/scripts/check-metrics-standard.py checks those
// two files against each other and against every dashboard, rule and HPA.
// This test closes the loop from the other side: it builds the real
// production metric wiring (setupTelemetry's gincommon config, then
// initMetrics), drives every business recorder once, and checks what a scrape
// actually serves against the inventory.

const (
	inventoryPath = "../../deploy/monitoring/metrics-inventory.yaml"
	registryPath  = "../../deploy/monitoring/metrics-registry.yaml"
)

type inventoryFile struct {
	Service                    string   `yaml:"service"`
	Domain                     string   `yaml:"domain"`
	ServicePrefix              string   `yaml:"service_prefix"`
	ConstLabels                []string `yaml:"const_labels"`
	AdditionalProhibitedLabels []string `yaml:"additional_prohibited_labels"`
	RuntimePrefixes            []string `yaml:"runtime_prefixes"`
	Metrics                    []struct {
		Name        string              `yaml:"name"`
		Tier        string              `yaml:"tier"`
		Type        string              `yaml:"type"`
		Labels      *[]string           `yaml:"labels"`
		LabelValues map[string][]string `yaml:"label_values"`
	} `yaml:"metrics"`
}

type registryFile struct {
	ProhibitedLabels []string `yaml:"prohibited_labels"`
	Labels           map[string]struct {
		Values any `yaml:"values"`
	} `yaml:"labels"`
}

func loadYAML(t *testing.T, path string, into any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func metricType(mf *dto.MetricFamily) string {
	switch mf.GetType() {
	case dto.MetricType_COUNTER:
		return "counter"
	case dto.MetricType_GAUGE:
		return "gauge"
	case dto.MetricType_HISTOGRAM:
		return "histogram"
	case dto.MetricType_SUMMARY:
		return "summary"
	default:
		return "untyped"
	}
}

// contractEnvironment is the ENVIRONMENT the production wiring is tested
// with. TestMain initializes gincommon with it before any test of this
// package runs, since the first initialization in a process wins.
const contractEnvironment = "production"

func TestMain(m *testing.M) {
	// The identity must not depend on the developer's environment: the
	// Makefile exports APP_NAME from .env, and a stale value there (for
	// example the pre-standard group-mapping-jit-config) changes the
	// service name and so the Tier 3 prefix gincommon enforces. Test the
	// built-in name, which is what the chart and .env.example set.
	_ = os.Unsetenv("APP_NAME")
	_ = gincommon.ObservabilityMiddlewares(gincommonConfig(nil, contractEnvironment))
	os.Exit(m.Run())
}

func TestMetricsContract_ScrapeMatchesInventory(t *testing.T) {
	var inv inventoryFile
	var reg registryFile
	loadYAML(t, inventoryPath, &inv)
	loadYAML(t, registryPath, &reg)

	// The production wiring, in the order run() uses it.
	environment := contractEnvironment
	cfg := gincommonConfig(nil, environment)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(gincommon.ObservabilityMiddlewares(cfg)...)
	engine.GET("/probe", func(c *gin.Context) { c.Status(http.StatusOK) })
	metrics, err := initMetrics(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Touch every business series, and one HTTP request for gincommon's.
	ctx := context.Background()
	metrics.RecordWrite(ctx, "dept_role", "success")
	metrics.RecordResolutionCall(ctx, "success")
	metrics.RecordOffboardingCascade(ctx, "success")
	metrics.RecordCacheHit(observability.CacheKeyMappings, true)
	metrics.RecordUnknownEventAcknowledged(consumeradapter.ConsumerName, "SomethingNew")
	metrics.RecordCacheInvalidationFailure()
	metrics.SetDBUp(true)
	metrics.RecordRequestTimeout("/api/v1/tenants/:id/group-mappings/departments")
	metrics.InitDeadLetterSeries(consumeradapter.QueueName, "TenantMembershipsPurged")
	metrics.RecordMessageDeadLettered(consumeradapter.QueueName, "TenantMembershipsPurged", observability.DLQReasonRetriesExhausted)
	metrics.RecordCatalogRequest(0.042, true)
	// ADR-0009 metrics — must be touched so the histograms appear in the scrape.
	metrics.RecordRolesCatalogRequest(0.025, true)
	metrics.RecordRolesInvalidation("success")
	metrics.RecordWriteDuration(ctx, "dept_role", "success", 0.1)
	metrics.RecordResolutionDuration(ctx, "success", 0.012)
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/probe", http.NoBody))

	// METRICS_SCRAPE_OUT=<file> saves this scrape in the exposition format,
	// for metricslint check (the platform standard's scrape validator).
	if out := os.Getenv("METRICS_SCRAPE_OUT"); out != "" {
		rec := httptest.NewRecorder()
		gincommon.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
		if writeErr := os.WriteFile(out, rec.Body.Bytes(), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}

	families, err := gincommon.MetricsGatherer().Gather()
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]int{}
	for i, m := range inv.Metrics {
		byName[m.Name] = i
	}
	prohibited := append(slices.Clone(reg.ProhibitedLabels), inv.AdditionalProhibitedLabels...)
	envValues, _ := reg.Labels[observability.LabelEnvironment].Values.([]any)
	wantEnv := observability.NormalizeEnvironment(environment)
	if !slices.Contains(envValues, any(wantEnv)) {
		t.Fatalf("environment %q is not in the registry vocabulary %v", wantEnv, envValues)
	}

	seen := map[string]bool{}
	for _, mf := range families {
		name := mf.GetName()
		runtime := slices.ContainsFunc(inv.RuntimePrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
		for _, series := range mf.GetMetric() {
			labels := map[string]string{}
			for _, l := range series.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			for _, p := range prohibited {
				if _, bad := labels[p]; bad {
					t.Errorf("%s carries prohibited label %q", name, p)
				}
			}
			if runtime {
				continue
			}
			if labels[observability.LabelDomain] != inv.Domain {
				t.Errorf("%s: domain=%q, want %q (required, injected centrally)", name, labels[observability.LabelDomain], inv.Domain)
			}
			if labels[observability.LabelEnvironment] != wantEnv {
				t.Errorf("%s: environment=%q, want %q (required, injected centrally)", name, labels[observability.LabelEnvironment], wantEnv)
			}
			if labels["service"] != cfg.ServiceName {
				t.Errorf("%s: service=%q, want %q (required, injected centrally)", name, labels["service"], cfg.ServiceName)
			}
			if _, ok := labels["version"]; ok && name != "platform_build_info" {
				t.Errorf("%s: version is allowed only on platform_build_info", name)
			}
		}
		if runtime {
			continue
		}
		i, ok := byName[name]
		if !ok {
			t.Errorf("%s is served on /metrics but missing from %s", name, inventoryPath)
			continue
		}
		seen[name] = true
		entry := inv.Metrics[i]
		if got := metricType(mf); got != entry.Type {
			t.Errorf("%s: type %s, inventory says %s", name, got, entry.Type)
		}
		if entry.Labels == nil {
			continue
		}
		want := slices.DeleteFunc(slices.Clone(*entry.Labels), func(l string) bool { return slices.Contains(inv.ConstLabels, l) })
		slices.Sort(want)
		for _, series := range mf.GetMetric() {
			var got []string
			for _, l := range series.GetLabel() {
				if slices.Contains(inv.ConstLabels, l.GetName()) {
					continue
				}
				got = append(got, l.GetName())
				if allowed, ok := entry.LabelValues[l.GetName()]; ok && !slices.Contains(allowed, l.GetValue()) {
					t.Errorf("%s: %s=%q is not an allowed value %v", name, l.GetName(), l.GetValue(), allowed)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: labels %v, inventory says %v", name, got, want)
			}
		}
	}

	// Every metric this service emits itself was driven above, so each must have been scraped: the inventory cannot
	// list a metric that no longer exists.
	for _, m := range inv.Metrics {
		if m.Tier != "library" && !seen[m.Name] {
			t.Errorf("%s is in %s but was not served on /metrics", m.Name, inventoryPath)
		}
	}
}
