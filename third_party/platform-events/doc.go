// Package events provides the shared queue-consumer primitives used across
// the organization's backend services: a transport-agnostic QueueClient
// abstraction (backed in production by AWS SQS), a Handler contract, and a
// Consumer poller that manages long-polling, concurrency, and
// visibility-timeout semantics. Retry counting and dead-letter routing are
// configured on the queue's redrive policy (maxReceiveCount) at the
// infrastructure level; this package surfaces the current receive count to
// the Handler on every delivery so handlers can make idempotency and
// logging decisions, but it never deletes the queue's DLQ routing decision
// itself.
//
// This package is intentionally receive-only: it has no publish/send API.
// Services that only consume events, like group-mapping-jit-config, import
// nothing here that could be used to emit an event.
//
// This is a locally vendored stand-in for the organization's internal
// platform-events module, mirroring its public API so that services can be
// built and tested without access to the private module registry.
package events
