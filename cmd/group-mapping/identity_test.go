package main

import (
	"context"
	"testing"

	nooptrace "go.opentelemetry.io/otel/trace/noop"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// TestMain (metrics_contract_test.go) initializes gincommon exactly as
// run() does, through gincommonConfig. NewRouter then repeats that identity
// on both engines, with the build version run() passes it
// (ginCfg.BuildVersion) and the raw ENVIRONMENT as DocsConfig.Environment:
// gincommon panics on any mismatch, so this is the startup path's
// identity contract.
func TestRouterRepeatsTheTelemetryIdentity(t *testing.T) {
	ginCfg := gincommonConfig(nil, contractEnvironment)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("NewRouter re-identified the process: %v", r)
		}
	}()
	router := httpadapter.NewRouter(stubService{}, stubPinger{}, stubPinger{}, stubPinger{}, nil,
		nooptrace.NewTracerProvider().Tracer("test"), nil, ginCfg.BuildVersion,
		httpadapter.DocsConfig{Environment: contractEnvironment}, nil)
	if router.Handler() == nil || router.InternalHandler() == nil {
		t.Fatal("router not built")
	}
}

type stubPinger struct{}

func (stubPinger) Ping(context.Context) error { return nil }

// stubService satisfies port.GroupMappingService; the test never calls it.
type stubService struct{ port.GroupMappingService }
