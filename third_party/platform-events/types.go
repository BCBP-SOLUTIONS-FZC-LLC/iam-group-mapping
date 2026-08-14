package events

import "context"

// Message is a single delivery from a queue.
type Message struct {
	// MessageID is the broker-assigned message identifier.
	MessageID string
	// Body is the raw message payload (typically JSON).
	Body string
	// ReceiptHandle identifies this specific delivery for Delete /
	// ChangeVisibility calls. It changes on every redelivery.
	ReceiptHandle string
	// ReceiveCount is the number of times this message has been delivered,
	// including the current delivery (starts at 1).
	ReceiveCount int
	// Attributes carries broker message attributes (e.g. event metadata).
	Attributes map[string]string
}

// Handler processes a single message. Returning a non-nil error leaves the
// message on the queue (it is not deleted); it becomes eligible for
// redelivery once its visibility timeout elapses, and is routed to the
// queue's configured dead-letter queue once the broker's maxReceiveCount is
// exceeded.
type Handler interface {
	Handle(ctx context.Context, msg Message) error
}

// QueueClient abstracts the minimal set of queue operations a Consumer
// needs, so that production code can be backed by AWS SQS while tests use
// an in-memory fake.
type QueueClient interface {
	// Receive long-polls for up to maxMessages messages, waiting up to
	// waitSeconds for at least one to arrive.
	Receive(ctx context.Context, maxMessages int32, waitSeconds int32) ([]Message, error)
	// Delete permanently removes a successfully processed message.
	Delete(ctx context.Context, receiptHandle string) error
	// ChangeVisibility extends or shortens how long a delivered message
	// stays invisible to other consumers before becoming eligible for
	// redelivery.
	ChangeVisibility(ctx context.Context, receiptHandle string, visibilityTimeoutSeconds int32) error
}
