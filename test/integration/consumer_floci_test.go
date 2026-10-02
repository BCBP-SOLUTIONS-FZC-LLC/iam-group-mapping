//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
)

// These tests run tenant-lifecycle-groupmap-q's real consumer options
// (consumeradapter.Options — exactly what cmd/group-mapping uses)
// against a floci SQS queue configured like production (RedrivePolicy
// maxReceiveCount=5). Queues are driven over floci's SQS JSON protocol with
// plain HTTP; the consumer builds its own client via events.NewSQSConsumer,
// just as main.go does.

var (
	flociOnce     sync.Once
	flociEndpoint string
	flociErr      error
)

func startFloci(t *testing.T) string {
	t.Helper()
	flociOnce.Do(func() {
		ctx := context.Background()
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        "floci/floci:2.1.0",
				ExposedPorts: []string{"4566/tcp"},
				Env:          map[string]string{"FLOCI_DEFAULT_REGION": "ap-south-1", "FLOCI_DEFAULT_ACCOUNT_ID": "000000000000"},
				WaitingFor:   wait.ForLog("Ready.").WithStartupTimeout(60 * time.Second),
			},
			Started: true,
		})
		if err != nil {
			flociErr = err
			return
		}
		host, err := c.Host(ctx)
		if err != nil {
			flociErr = err
			return
		}
		port, err := c.MappedPort(ctx, "4566/tcp")
		if err != nil {
			flociErr = err
			return
		}
		flociEndpoint = fmt.Sprintf("http://%s:%s", host, port.Port())
	})
	if flociErr != nil {
		t.Skipf("skipping — floci unavailable (%v)", flociErr)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	return flociEndpoint
}

// sqsCall invokes one floci SQS JSON-protocol action.
func sqsCall(t *testing.T, endpoint, action string, in map[string]any) map[string]any {
	t.Helper()
	payload, err := json.Marshal(in)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "AmazonSQS."+action)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.Less(t, resp.StatusCode, 300, "%s: %v", action, out)
	return out
}

// newQueueWithDLQ creates a queue + DLQ pair with production's redrive policy.
func newQueueWithDLQ(t *testing.T, endpoint string) (queueURL, dlqURL string) {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	dlqURL = sqsCall(t, endpoint, "CreateQueue", map[string]any{"QueueName": "tenant-lifecycle-groupmap-q-dlq-" + suffix})["QueueUrl"].(string)
	dlqArn := sqsCall(t, endpoint, "GetQueueAttributes", map[string]any{"QueueUrl": dlqURL, "AttributeNames": []string{"QueueArn"}})["Attributes"].(map[string]any)["QueueArn"].(string)
	queueURL = sqsCall(t, endpoint, "CreateQueue", map[string]any{
		"QueueName":  "tenant-lifecycle-groupmap-q-" + suffix,
		"Attributes": map[string]string{"RedrivePolicy": `{"deadLetterTargetArn":"` + dlqArn + `","maxReceiveCount":"5"}`},
	})["QueueUrl"].(string)
	return queueURL, dlqURL
}

func queueDepth(t *testing.T, endpoint, url string) string {
	t.Helper()
	return sqsCall(t, endpoint, "GetQueueAttributes", map[string]any{"QueueUrl": url, "AttributeNames": []string{"ApproximateNumberOfMessages"}})["Attributes"].(map[string]any)["ApproximateNumberOfMessages"].(string)
}

// envelopeBody builds a TenantMembershipsPurged envelope. glueFramed mimics
// iam-org-membership's GlueCodec: data = base64([0x03][0x00][UUID] + JSON)
// and dataschema = the version UUID.
func envelopeBody(t *testing.T, tenantID string, glueFramed bool) string {
	t.Helper()
	payload := []byte(`{"tenant_id":"` + tenantID + `","actor_id":"` + tenantID + `"}`)
	env := map[string]any{
		"id": uuid.NewString(), "type": "TenantMembershipsPurged", "source": "iam-org-membership",
		"specversion": "1", "tenant_id": tenantID, "time": time.Now().UTC(),
		"data": json.RawMessage(payload),
	}
	if glueFramed {
		version := uuid.New()
		framed := append([]byte{0x03, 0x00}, version[:]...)
		framed = append(framed, payload...)
		data, err := json.Marshal(framed) // []byte → base64 JSON string (platform-events' WrapCodecPayload format)
		require.NoError(t, err)
		env["data"] = json.RawMessage(data)
		env["dataschema"] = version.String()
	}
	body, err := json.Marshal(env)
	require.NoError(t, err)
	return string(body)
}

// errLogger records Error calls (DeadLetterHandler logs one per observation).
type errLogger struct{ errors atomic.Int32 }

func (l *errLogger) Debug(string, map[string]any) {}
func (l *errLogger) Info(string, map[string]any)  {}
func (l *errLogger) Warn(string, map[string]any)  {}
func (l *errLogger) Error(string, map[string]any) { l.errors.Add(1) }

func startConsumer(t *testing.T, endpoint, queueURL string, handler events.Handler, log *errLogger) {
	t.Helper()
	cons, err := events.NewSQSConsumer(
		events.SQSConfig{QueueURL: queueURL, Region: "ap-south-1", EndpointURL: endpoint, MaxMessages: 1, WaitSeconds: 1},
		handler,
		consumeradapter.Options(consumeradapter.Settings{Concurrency: 1, VisibilityTimeout: time.Second}, log, nil)...,
	)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = cons.Start(ctx) }()
	t.Cleanup(func() { cancel(); _ = cons.Stop() })
}

// A TenantMembershipsPurged published through iam-org-membership's Glue
// codec reaches the handler (header stripped by platform-events events.GlueDecodeCodec) and is deleted.
// Without WithConsumerCodec, platform-events fails decode before Handle.
func TestConsumer_GlueEncodedPurge_ReachesHandler(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, _ := newQueueWithDLQ(t, endpoint)
	tenantID := uuid.NewString()
	sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": queueURL, "MessageBody": envelopeBody(t, tenantID, true)})

	got := make(chan events.Envelope[json.RawMessage], 1)
	startConsumer(t, endpoint, queueURL, func(_ context.Context, env events.Envelope[json.RawMessage]) error {
		got <- env
		return nil
	}, &errLogger{})

	select {
	case env := <-got:
		assert.Equal(t, tenantID, env.TenantID)
		assert.JSONEq(t, `{"tenant_id":"`+tenantID+`","actor_id":"`+tenantID+`"}`, string(env.Payload), "payload must arrive header-stripped")
	case <-time.After(30 * time.Second):
		t.Fatal("handler never received the Glue-encoded message — decode failed")
	}
	require.Eventually(t, func() bool { return queueDepth(t, endpoint, queueURL) == "0" }, 30*time.Second, 500*time.Millisecond, "message not deleted")
}

// A message that keeps failing is seen by the handler on deliveries 1-4;
// DeadLetterHandler observes the 5th (one Error log) before SQS's own
// RedrivePolicy (maxReceiveCount=5) moves it to the DLQ.
func TestConsumer_DeadLetterHandlerObservesBeforeRedrive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, dlqURL := newQueueWithDLQ(t, endpoint)
	sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": queueURL, "MessageBody": envelopeBody(t, uuid.NewString(), false)})

	var calls atomic.Int32
	log := &errLogger{}
	startConsumer(t, endpoint, queueURL, func(context.Context, events.Envelope[json.RawMessage]) error {
		calls.Add(1)
		return fmt.Errorf("transient failure")
	}, log)

	require.Eventually(t, func() bool { return queueDepth(t, endpoint, dlqURL) == "1" }, 60*time.Second, 500*time.Millisecond, "SQS never redrove the message to the DLQ")
	assert.EqualValues(t, 1, log.errors.Load(), "DeadLetterHandler must observe the message exactly once before SQS redrives it")
	assert.EqualValues(t, 4, calls.Load(), "the handler sees deliveries 1-4, DeadLetterHandler the 5th")
}
