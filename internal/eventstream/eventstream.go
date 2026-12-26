// Package eventstream implements the durable JetStream event transport used
// between the relay/control publishers and workers.
//
// Events are published to a WorkQueue stream scoped by kv_prefix
// (FORGEAGENT_<prefix>_EVENTS, subject prefix evt.<prefix>.>). Workers bind durable
// pull consumers per project/domain, acknowledge explicitly and let JetStream
// redeliver unacknowledged messages. A compact inflight journal in KV tracks
// every published event so messages that pass the stream TTL before being
// processed can be dead-lettered and replayed from the control plane.
package eventstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	defaultEventTTL     = 24 * time.Hour
	defaultAckWait      = 30 * time.Second
	defaultMaxDeliver   = 5
	defaultPublishWait  = 5 * time.Second
	consumerNameMaxSize = 120
)

// Config carries the event stream settings shared by relay, worker and control.
type Config struct {
	Prefix     string
	EventTTL   time.Duration
	AckWait    time.Duration
	MaxDeliver int
}

// NormalizePrefix returns a safe non-empty prefix for subjects, stream and
// bucket names. Config validation should already reject invalid tokens.
func NormalizePrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "forgeagent"
	}
	return prefix
}

func (c Config) normalized() Config {
	c.Prefix = NormalizePrefix(c.Prefix)
	if c.EventTTL <= 0 {
		c.EventTTL = defaultEventTTL
	}
	if c.AckWait <= 0 {
		c.AckWait = defaultAckWait
	}
	if c.MaxDeliver < 1 {
		c.MaxDeliver = defaultMaxDeliver
	}
	return c
}

// StreamName returns the JetStream stream name for a kv_prefix.
func StreamName(prefix string) string {
	return "FORGEAGENT_" + NormalizePrefix(prefix) + "_EVENTS"
}

// StreamSubjectFilter returns the wildcard subject the event stream captures.
func StreamSubjectFilter(prefix string) string {
	return "evt." + NormalizePrefix(prefix) + ".>"
}

// EventSubjectFilter returns the wildcard subject for one provider/project/domain.
func EventSubjectFilter(prefix, provider, project, domain string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		provider = event.ProviderGitea
	}
	return fmt.Sprintf("evt.%s.%s.%s.%s.>", NormalizePrefix(prefix), provider, project, domain)
}

// ConsumerName returns the deterministic durable pull-consumer name for a
// project/domain. Overlong names are shortened with a stable hash.
func ConsumerName(prefix, project, domain string) string {
	raw := fmt.Sprintf("event_%s_%s_%s", NormalizePrefix(prefix), project, domain)
	if len(raw) <= consumerNameMaxSize {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return raw[:consumerNameMaxSize-17] + "_" + hex.EncodeToString(sum[:8])
}

// EnsureStream creates the JetStream event stream when it does not exist and
// applies the configured TTL / subject filter when it does. It is idempotent
// and safe to race across relay/worker/control processes.
func EnsureStream(js nats.JetStreamContext, cfg Config) error {
	if js == nil {
		return errors.New("jetstream context is nil")
	}
	cfg = cfg.normalized()
	name := StreamName(cfg.Prefix)
	filter := StreamSubjectFilter(cfg.Prefix)
	dupWindow := duplicateWindow(cfg.EventTTL)
	if info, err := js.StreamInfo(name); err == nil {
		cur := info.Config
		wantSubjects := []string{filter}
		if cur.MaxAge == cfg.EventTTL && stringSlicesEqual(cur.Subjects, wantSubjects) &&
			cur.Retention == nats.WorkQueuePolicy && cur.Duplicates == dupWindow {
			return nil
		}
		cur.Subjects = wantSubjects
		cur.MaxAge = cfg.EventTTL
		cur.Duplicates = dupWindow
		// Retention and storage are immutable once a stream exists; keep the
		// current values so updating TTL never fails on immutable fields.
		if _, uerr := js.UpdateStream(&cur); uerr != nil {
			return fmt.Errorf("update event stream %s: %w", name, uerr)
		}
		return nil
	} else if !errors.Is(err, nats.ErrStreamNotFound) {
		return fmt.Errorf("inspect event stream %s: %w", name, err)
	}
	_, err := js.AddStream(&nats.StreamConfig{
		Name:       name,
		Subjects:   []string{filter},
		Retention:  nats.WorkQueuePolicy,
		MaxAge:     cfg.EventTTL,
		Storage:    nats.FileStorage,
		Discard:    nats.DiscardOld,
		Duplicates: dupWindow,
	})
	if err == nil {
		return nil
	}
	// Another process may have created the stream concurrently.
	if _, infoErr := js.StreamInfo(name); infoErr == nil {
		return nil
	}
	return fmt.Errorf("create event stream %s: %w", name, err)
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// duplicateWindow bounds JetStream's message dedupe window. NATS rejects a
// duplicate window larger than the stream MaxAge, so short TTLs (mainly tests)
// shrink the window instead of failing stream creation.
func duplicateWindow(eventTTL time.Duration) time.Duration {
	const max = 2 * time.Minute
	if eventTTL > 0 && eventTTL < max {
		return eventTTL
	}
	return max
}

// EnsureConsumer creates the durable pull consumer for one project/domain when
// missing, updates retry/ack settings when they differ, and returns its
// durable name and filter subject.
func EnsureConsumer(js nats.JetStreamContext, cfg Config, provider, project, domain string) (name, filter string, err error) {
	if js == nil {
		return "", "", errors.New("jetstream context is nil")
	}
	cfg = cfg.normalized()
	stream := StreamName(cfg.Prefix)
	name = ConsumerName(cfg.Prefix, project, domain)
	filter = EventSubjectFilter(cfg.Prefix, provider, project, domain)
	if info, infoErr := js.ConsumerInfo(stream, name); infoErr == nil {
		cur := info.Config
		if cur.FilterSubject != filter || cur.AckWait != cfg.AckWait || cur.MaxDeliver != cfg.MaxDeliver {
			cur.FilterSubject = filter
			cur.AckWait = cfg.AckWait
			cur.MaxDeliver = cfg.MaxDeliver
			if _, uerr := js.UpdateConsumer(stream, &cur); uerr != nil {
				return "", "", fmt.Errorf("update event consumer %s/%s: %w", stream, name, uerr)
			}
		}
		return name, filter, nil
	} else if !errors.Is(infoErr, nats.ErrConsumerNotFound) {
		return "", "", fmt.Errorf("inspect event consumer %s/%s: %w", stream, name, infoErr)
	}
	_, err = js.AddConsumer(stream, &nats.ConsumerConfig{
		Durable:       name,
		FilterSubject: filter,
		AckPolicy:     nats.AckExplicitPolicy,
		AckWait:       cfg.AckWait,
		MaxDeliver:    cfg.MaxDeliver,
		DeliverPolicy: nats.DeliverAllPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
	})
	if err == nil {
		return name, filter, nil
	}
	if _, infoErr := js.ConsumerInfo(stream, name); infoErr == nil {
		return name, filter, nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "already") || errors.Is(err, nats.ErrConsumerNameAlreadyInUse) {
		return name, filter, nil
	}
	return "", "", fmt.Errorf("create event consumer %s/%s: %w", stream, name, err)
}

// Journal is the subset of the KV store used by the publisher to track
// inflight events for TTL expiry -> DLQ sweeps. It may be nil (file fallback).
type Journal interface {
	PutInflight(state.InflightRecord) error
	DeleteInflight(project, delivery string) error
}

// Publisher publishes events to JetStream with PubAck and journals accepted
// events in KV for TTL expiry tracking and DLQ capture.
type Publisher struct {
	js      nats.JetStreamContext
	cfg     Config
	journal Journal
	timeout time.Duration
	now     func() time.Time
	stream  string
}

// NewPublisher creates the JetStream event publisher and ensures the event
// stream exists.
func NewPublisher(nc *nats.Conn, cfg Config, journal Journal, timeout time.Duration) (*Publisher, error) {
	if nc == nil {
		return nil, errors.New("nats connection is nil")
	}
	if timeout <= 0 {
		timeout = defaultPublishWait
	}
	cfg = cfg.normalized()
	js, err := nc.JetStream()
	if err != nil {
		return nil, fmt.Errorf("jetstream context: %w", err)
	}
	if err := EnsureStream(js, cfg); err != nil {
		return nil, err
	}
	return &Publisher{
		js:      js,
		cfg:     cfg,
		journal: journal,
		timeout: timeout,
		now:     func() time.Time { return time.Now().UTC() },
		stream:  StreamName(cfg.Prefix),
	}, nil
}

// StreamName returns the event stream used by this publisher.
func (p *Publisher) StreamName() string { return p.stream }

func messageID(b event.Event) string {
	sum := sha256.Sum256([]byte(b.Provider + ":" + b.Project + ":" + b.Delivery))
	return hex.EncodeToString(sum[:16])
}

// Publish implements the relay/control Publisher interface. It waits for a
// JetStream PubAck so the HTTP layer only accepts a webhook once the event is
// stored durably by the stream.
func (p *Publisher) Publish(ctx context.Context, subject string, data []byte) error {
	if p == nil || p.js == nil {
		return errors.New("jetstream publisher is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	if strings.TrimSpace(subject) == "" {
		return errors.New("jetstream publish: subject is empty")
	}
	opts := []nats.PubOpt{nats.Context(reqCtx)}
	var parsed event.Event
	hasEvent := false
	if b, err := event.ParseEvent(data); err == nil {
		parsed = b
		hasEvent = true
		if want := b.SubjectForPrefix(p.cfg.Prefix); subject != want {
			return fmt.Errorf("jetstream publish: subject %q does not match event subject %q", subject, want)
		}
		opts = append(opts, nats.MsgId(messageID(b)))
	}
	ack, err := p.js.Publish(subject, data, opts...)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("jetstream publish %s: %w", subject, context.DeadlineExceeded)
		}
		return fmt.Errorf("jetstream publish %s: %w", subject, err)
	}
	if ack == nil {
		return fmt.Errorf("jetstream publish %s: missing puback", subject)
	}
	if hasEvent && p.journal != nil {
		now := p.now()
		rec := state.InflightRecord{
			Event:       parsed,
			Subject:     subject,
			PublishedAt: now.Format(time.RFC3339Nano),
			ExpiresAt:   now.Add(p.cfg.EventTTL).Format(time.RFC3339Nano),
		}
		if err := p.journal.PutInflight(rec); err != nil {
			return fmt.Errorf("journal inflight event %s/%s: %w", parsed.Project, parsed.Delivery, err)
		}
	}
	return nil
}
