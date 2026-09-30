package consumer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
)

func glueFrame(payload []byte) []byte {
	v := uuid.New()
	return append(append([]byte{0x03, 0x00}, v[:]...), payload...)
}

func TestGlueDecoder_StripsHeader(t *testing.T) {
	payload := []byte(`{"tenant_id":"t","actor_id":"a"}`)
	got, err := GlueDecoder{}.Decode(context.Background(), uuid.NewString(), glueFrame(payload))
	require.NoError(t, err)
	assert.JSONEq(t, string(payload), string(got))
}

func TestGlueDecoder_RejectsBadFrames(t *testing.T) {
	_, err := GlueDecoder{}.Decode(context.Background(), "x", []byte("short"))
	assert.ErrorContains(t, err, "shorter than")

	bad := glueFrame([]byte(`{}`))
	bad[0] = 0xFF
	_, err = GlueDecoder{}.Decode(context.Background(), "x", bad)
	assert.ErrorContains(t, err, "unexpected header version")

	compressed := glueFrame([]byte(`{}`))
	compressed[1] = 0x05
	_, err = GlueDecoder{}.Decode(context.Background(), "x", compressed)
	assert.ErrorContains(t, err, "unsupported compression")
}

func TestGlueDecoder_EncodeAlwaysFails(t *testing.T) {
	_, _, err := GlueDecoder{}.Encode(context.Background(), "TenantMembershipsPurged", json.RawMessage(`{}`))
	assert.ErrorContains(t, err, "decode-only")
}

// countingLogger counts Error calls.
type countingLogger struct{ errors int }

func (l *countingLogger) Debug(string, map[string]any) {}
func (l *countingLogger) Info(string, map[string]any)  {}
func (l *countingLogger) Warn(string, map[string]any)  {}
func (l *countingLogger) Error(string, map[string]any) { l.errors++ }

// DeadLetterHandler must never return nil: platform-events deletes a
// message whose dead-letter handler succeeds, so nil would drop a poison
// message before SQS could move it to the DLQ.
func TestDeadLetterHandler_LogsAndNeverAcks(t *testing.T) {
	log := &countingLogger{}
	err := DeadLetterHandler(log)(context.Background(), events.Envelope[json.RawMessage]{ID: "e", Type: "TenantMembershipsPurged", TenantID: "t"})
	require.Error(t, err)
	assert.Equal(t, 1, log.errors)
}

func TestOptions_IncludesDecoderAndDeadLetterObserver(t *testing.T) {
	assert.Len(t, Options(4, &countingLogger{}), 4, "concurrency, max-receive-count, dead-letter handler, consumer codec")
	assert.Equal(t, 4, dlqObserveReceiveCount, "must stay one short of the queue's RedrivePolicy maxReceiveCount=5")
}
