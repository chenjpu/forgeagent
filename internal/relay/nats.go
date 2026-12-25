package relay

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/eventstream"
)

// NATSPublisher publishes events to the JetStream event stream and waits for a
// PubAck before the relay/control plane accepts the event. When journal is
// non-nil, accepted events are also tracked in the KV inflight journal so TTL
// expiry can move them into the DLQ.
type NATSPublisher struct {
	inner *eventstream.Publisher
}

// NewNATSPublisher ensures the event stream exists and wraps a JetStream
// event publisher.
func NewNATSPublisher(nc *nats.Conn, cfg eventstream.Config, journal eventstream.Journal, timeout time.Duration) (*NATSPublisher, error) {
	p, err := eventstream.NewPublisher(nc, cfg, journal, timeout)
	if err != nil {
		return nil, err
	}
	return &NATSPublisher{inner: p}, nil
}

// Publish implements Publisher. A timeout is reported as
// context.DeadlineExceeded so the HTTP layer can return 504.
func (p *NATSPublisher) Publish(ctx context.Context, subject string, data []byte) error {
	if p == nil || p.inner == nil {
		return errors.New("jetstream publisher is not initialized")
	}
	return p.inner.Publish(ctx, subject, data)
}

// StreamName returns the JetStream stream used for events.
func (p *NATSPublisher) StreamName() string {
	if p == nil || p.inner == nil {
		return ""
	}
	return p.inner.StreamName()
}
