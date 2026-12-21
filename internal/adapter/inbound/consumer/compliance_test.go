package consumer_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	consumer "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
)

// TestEventsRoutingCompliance walks every .go file under internal/ and cmd/
// and fails if any imports an AWS SDK package directly. All event consumption,
// DLQ publishing, Glue decoding, inbox dedup and processed-message operations
// MUST go through platform-events/v2. golangci-lint's depguard rule
// events-through-platform-events (.golangci.yml) enforces this at lint time;
// this test closes the loop at unit-test time.
func TestEventsRoutingCompliance(t *testing.T) {
	forbidden := []string{
		// AWS SDK v2 service packages — use platform-events APIs instead.
		"github.com/aws/aws-sdk-go-v2/service/sqs",
		"github.com/aws/aws-sdk-go-v2/service/sns",
		"github.com/aws/aws-sdk-go-v2/service/eventbridge",
		// AWS SDK v2 root / config / credentials — platform-events owns all AWS config.
		"github.com/aws/aws-sdk-go-v2/aws",
		"github.com/aws/aws-sdk-go-v2/config",
		"github.com/aws/aws-sdk-go-v2/credentials",
		// AWS SDK v1 — use platform-events/v2 exclusively.
		"github.com/aws/aws-sdk-go",
	}

	root := filepath.Join("..", "..", "..", "..")
	fset := token.NewFileSet()

	_ = fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if !strings.HasPrefix(path, "internal/") && !strings.HasPrefix(path, "cmd/") {
			return nil
		}
		if strings.HasPrefix(path, "vendor/") {
			return nil
		}
		full := filepath.Join(root, path)
		f, parseErr := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
		if parseErr != nil {
			return nil
		}
		for _, imp := range f.Imports {
			if imp.Path == nil {
				continue
			}
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					t.Errorf(
						"%s: imports %q directly — all SQS/SNS/EventBridge operations MUST go through "+
							"platform-events/v2 (events.NewSQSConsumer, events.NewSQSDLQPublisher, "+
							"events.GlueDecodeCodec, inbox.Handler/NewStore); "+
							"see .golangci.yml rule events-through-platform-events",
						path, importPath,
					)
				}
			}
		}
		return nil
	})
}

// TestConsumedEventTypesRegistered pins that every event type handled by any
// consumer in this package is listed in ConsumedEventTypes.
// events.InitMetrics (cmd/group-mapping/telemetry.go) calls
// events.WithEventTypes(ConsumedEventTypes...) to pre-register label values,
// so an unlisted type folds into "__other__" in platform_messages_processed_total
// and cannot be reliably alerted on by name.
func TestConsumedEventTypesRegistered(t *testing.T) {
	registered := make(map[string]bool, len(consumer.ConsumedEventTypes))
	for _, et := range consumer.ConsumedEventTypes {
		registered[et] = true
	}

	// These are the event types each consumer's Handle method branches on.
	// Add a new entry here whenever a new Handle function is wired.
	required := []string{
		"TenantMembershipsPurged",  // offboarding_consumer.go
		"DepartmentCatalogChanged", // catalog_consumer.go
		"RoleCatalogChanged",       // roles_consumer.go (ADR-0009)
	}
	for _, et := range required {
		if !registered[et] {
			t.Errorf("event type %q is handled by a consumer but not in ConsumedEventTypes — "+
				"add it so events.InitMetrics pre-registers the label value", et)
		}
	}
}

// TestInboxDedupOnlyInOffboardingConsumer pins the design invariant that only
// the offboarding consumer uses platform-events' inbox dedup
// (inbox.Handler / WithDedup). The catalog consumer intentionally omits it:
// gm:departments cache invalidation is idempotent, so the DB round-trip for
// processed_events recording is unnecessary overhead.
//
// This is a documentation test. If the catalog consumer ever gains dedup,
// update the comment above and delete this test.
func TestInboxDedupOnlyInOffboardingConsumer(t *testing.T) {
	const pkgDir = "."
	dedupCount := 0

	_ = filepath.WalkDir(pkgDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		text := string(raw)
		// Count inbox.Handler and WithDedup calls, which both create a dedup wrapper.
		dedupCount += strings.Count(text, "inbox.Handler(")
		dedupCount += strings.Count(text, "WithDedup(")
		return nil
	})

	// Exactly 3:
	//   offboarding_consumer.go line 137: func (c *OffboardingConsumer) WithDedup(...)
	//   offboarding_consumer.go line 138: return inbox.Handler(ledger, c.Handle)
	//   pipeline.go line 56:              h := c.WithDedup(cfg.Ledger)
	const want = 3
	if dedupCount != want {
		t.Errorf("inbox dedup wrappers: got %d, want %d — "+
			"if a new consumer now uses inbox.Handler, update this test and document why dedup is needed",
			dedupCount, want)
	}
}

// TestGlueDecodeCodecOnBothConsumers verifies that both SQS consumers
// configure events.GlueDecodeCodec. iam-org-membership and iam-catalog-admin
// both publish Glue-framed messages; without the codec, dataschema causes
// platform-events to fail-decode every message before Handle runs.
func TestGlueDecodeCodecOnBothConsumers(t *testing.T) {
	const pkgDir = "."
	glueCount := 0

	_ = filepath.WalkDir(pkgDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		glueCount += strings.Count(string(raw), "events.GlueDecodeCodec{}")
		return nil
	})

	// Options() for the offboarding consumer + CatalogOptions() for the catalog
	// consumer + RolesOptions() for the roles consumer (ADR-0009).
	const want = 3
	if glueCount != want {
		t.Errorf("events.GlueDecodeCodec{} usages: got %d, want %d — "+
			"every SQS consumer must configure GlueDecodeCodec so Glue-framed messages "+
			"are decoded before Handle runs", glueCount, want)
	}
}
