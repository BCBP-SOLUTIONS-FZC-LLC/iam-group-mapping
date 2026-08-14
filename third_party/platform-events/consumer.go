package events

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// ConsumerConfig configures polling behaviour for a Consumer.
type ConsumerConfig struct {
	// MaxMessagesPerPoll bounds how many messages are requested per Receive
	// call (SQS caps this at 10).
	MaxMessagesPerPoll int32
	// WaitTimeSeconds is the long-poll wait time (SQS caps this at 20).
	WaitTimeSeconds int32
	// VisibilityTimeoutSeconds is re-applied to each message right before
	// it is handed to the Handler, so slow handlers don't race a default
	// queue-level visibility timeout.
	VisibilityTimeoutSeconds int32
	// Concurrency is the number of messages handled in parallel.
	Concurrency int
}

func (c ConsumerConfig) withDefaults() ConsumerConfig {
	if c.MaxMessagesPerPoll <= 0 {
		c.MaxMessagesPerPoll = 10
	}
	if c.WaitTimeSeconds <= 0 {
		c.WaitTimeSeconds = 20
	}
	if c.VisibilityTimeoutSeconds <= 0 {
		c.VisibilityTimeoutSeconds = 60
	}
	if c.Concurrency <= 0 {
		c.Concurrency = 4
	}
	return c
}

// Consumer polls a QueueClient and dispatches deliveries to a Handler.
type Consumer struct {
	client  QueueClient
	handler Handler
	cfg     ConsumerConfig
	logger  *slog.Logger
}

// NewConsumer builds a Consumer. logger must not be nil.
func NewConsumer(client QueueClient, handler Handler, cfg ConsumerConfig, logger *slog.Logger) *Consumer {
	return &Consumer{
		client:  client,
		handler: handler,
		cfg:     cfg.withDefaults(),
		logger:  logger,
	}
}

// Run polls until ctx is cancelled, dispatching each received message to the
// Handler with up to cfg.Concurrency messages in flight at once. It returns
// nil when ctx is cancelled (graceful shutdown), or a non-nil error if the
// queue client itself fails in a way that is not recoverable by retrying.
func (c *Consumer) Run(ctx context.Context) error {
	sem := make(chan struct{}, c.cfg.Concurrency)
	var wg sync.WaitGroup

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		default:
		}

		messages, err := c.client.Receive(ctx, c.cfg.MaxMessagesPerPoll, c.cfg.WaitTimeSeconds)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				wg.Wait()
				return nil
			}
			c.logger.Error("events: receive failed", slog.String("error", err.Error()))
			select {
			case <-ctx.Done():
				wg.Wait()
				return nil
			case <-time.After(time.Second):
			}
			continue
		}

		for _, msg := range messages {
			if err := c.client.ChangeVisibility(ctx, msg.ReceiptHandle, c.cfg.VisibilityTimeoutSeconds); err != nil {
				c.logger.Warn("events: extend visibility failed", slog.String("message_id", msg.MessageID), slog.String("error", err.Error()))
			}

			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				c.dispatch(ctx, msg)
			}()
		}
	}
}

func (c *Consumer) dispatch(ctx context.Context, msg Message) {
	if err := c.handler.Handle(ctx, msg); err != nil {
		c.logger.Error("events: handler failed, leaving message for redelivery",
			slog.String("message_id", msg.MessageID),
			slog.Int("receive_count", msg.ReceiveCount),
			slog.String("error", err.Error()),
		)
		return
	}
	if err := c.client.Delete(ctx, msg.ReceiptHandle); err != nil {
		c.logger.Error("events: delete after successful handling failed",
			slog.String("message_id", msg.MessageID),
			slog.String("error", err.Error()),
		)
	}
}
