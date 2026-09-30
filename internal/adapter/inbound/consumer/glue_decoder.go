package consumer

import (
	"context"
	"encoding/json"
	"fmt"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
)

const (
	glueHeaderVersion byte = 0x03 // AWS Glue Schema Registry wire-format magic byte
	glueNoCompression byte = 0x00 // compression byte: 0x00 none, 0x05 zlib
	glueHeaderSize    int  = 18   // 1 (version) + 1 (compression) + 16 (schema version UUID)
)

// GlueDecoder is the consumer-side events.Codec for tenant-lifecycle-groupmap-q,
// injected via events.WithConsumerCodec (cmd/group-mapping's
// Options). iam-org-membership publishes TenantMembershipsPurged
// through its own Glue codec whenever its registry is configured: the
// envelope then carries a non-empty dataschema and a base64 data field
// framed as [0x03][0x00][16-byte schema version UUID] + JSON.
// platform-events decodes that payload BEFORE calling Handle whenever
// dataschema is set — even though OffboardingConsumer only reads envelope
// fields — so without a consumer codec every such message fails decode, is
// retried, and ends up in the DLQ with the tenant's mappings never purged.
//
// Stripping the header is self-describing, so this needs no Glue client,
// registry name, or AWS permission — this service still registers and
// reads no schemas. Plain-JSON envelopes (no dataschema) bypass it
// entirely.
type GlueDecoder struct{}

var _ events.Codec = GlueDecoder{}

// Encode always fails — this service publishes zero events.
func (GlueDecoder) Encode(_ context.Context, eventType string, _ json.RawMessage) (encoded []byte, schemaVersionID string, err error) {
	return nil, "", fmt.Errorf("glue decoder: Encode(%q) called on a decode-only codec — this service publishes no events", eventType)
}

// Decode strips the 18-byte Glue wire-format header, returning the JSON
// payload.
func (GlueDecoder) Decode(_ context.Context, _ string, encoded []byte) (json.RawMessage, error) {
	if len(encoded) < glueHeaderSize {
		return nil, fmt.Errorf("glue decoder: encoded payload is %d bytes — shorter than the %d-byte Glue header", len(encoded), glueHeaderSize)
	}
	if encoded[0] != glueHeaderVersion {
		return nil, fmt.Errorf("glue decoder: unexpected header version byte 0x%02x — want 0x%02x", encoded[0], glueHeaderVersion)
	}
	// The producer (iam-org-membership's GlueCodec) never compresses. A
	// compressed payload would otherwise be handed on as "JSON" and fail
	// later with a misleading parse error — reject it here, clearly, so it
	// reaches the DLQ with the real reason.
	if encoded[1] != glueNoCompression {
		return nil, fmt.Errorf("glue decoder: unsupported compression byte 0x%02x — only uncompressed (0x00) payloads are supported", encoded[1])
	}
	return json.RawMessage(encoded[glueHeaderSize:]), nil
}
