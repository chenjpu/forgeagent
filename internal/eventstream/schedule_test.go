package eventstream

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestScheduleStreamAndMergeDueDelivery(t *testing.T) {
	nc, prefix := startEventStreamNATS(t)
	ctx := context.Background()
	jss, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	cfg := Config{Prefix: prefix, AckWait: 2 * time.Second, MaxDeliver: 3}
	if err := EnsureScheduleStream(ctx, jss, cfg); err != nil {
		t.Fatalf("EnsureScheduleStream: %v", err)
	}
	if err := EnsureScheduleStream(ctx, jss, cfg); err != nil {
		t.Fatalf("EnsureScheduleStream idempotent: %v", err)
	}
	name, filter, err := EnsureScheduleConsumer(ctx, jss, cfg, "demo")
	if err != nil {
		t.Fatalf("EnsureScheduleConsumer: %v", err)
	}
	if name != ScheduleConsumerName(prefix, "demo") || filter != MergeDueFilterSubject(prefix, "demo") {
		t.Fatalf("consumer name/filter = %q %q", name, filter)
	}
	cons, err := jss.Consumer(ctx, ScheduleStreamName(prefix), name)
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}
	deadline := time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
	due := MergeDue{
		Schema: MergeDueSchema, Project: "demo", PrNumber: 7,
		HeadSHA: "head7", PendingID: "pending123", Deadline: deadline.Format(time.RFC3339),
	}
	ref, err := PublishMergeDue(ctx, jss, prefix, due, deadline)
	if err != nil {
		t.Fatalf("PublishMergeDue: %v", err)
	}
	if ref.Stream != ScheduleStreamName(prefix) || ref.Sequence == 0 {
		t.Fatalf("schedule ref = %+v", ref)
	}
	// The due wake-up must not arrive before the scheduled deadline (allow 1s
	// scheduling granularity).
	waitUntil := time.Now().Add(7 * time.Second)
	for {
		msg, err := cons.Next(jetstream.FetchMaxWait(500 * time.Millisecond))
		if err != nil {
			if time.Now().After(waitUntil) {
				t.Fatalf("scheduled merge due not delivered: %v", err)
			}
			continue
		}
		if time.Now().UTC().Before(deadline.Add(-time.Second)) {
			t.Fatalf("scheduled merge due delivered early: now=%s deadline=%s", time.Now().UTC(), deadline)
		}
		got, err := ParseMergeDue(msg.Data())
		if err != nil {
			t.Fatalf("ParseMergeDue: %v", err)
		}
		if got.PendingID != due.PendingID || got.PrNumber != due.PrNumber || got.HeadSHA != due.HeadSHA {
			t.Fatalf("delivered merge due = %+v, want %+v", got, due)
		}
		if msg.Subject() != MergeDueTargetSubject(prefix, "demo", 7) {
			t.Fatalf("delivered subject = %q", msg.Subject())
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
		break
	}
}

func TestDeleteScheduledMessageCancelsDelivery(t *testing.T) {
	nc, prefix := startEventStreamNATS(t)
	ctx := context.Background()
	jss, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	cfg := Config{Prefix: prefix, AckWait: 2 * time.Second, MaxDeliver: 3}
	if err := EnsureScheduleStream(ctx, jss, cfg); err != nil {
		t.Fatalf("EnsureScheduleStream: %v", err)
	}
	name, _, err := EnsureScheduleConsumer(ctx, jss, cfg, "demo")
	if err != nil {
		t.Fatalf("EnsureScheduleConsumer: %v", err)
	}
	cons, err := jss.Consumer(ctx, ScheduleStreamName(prefix), name)
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}
	deadline := time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
	due := MergeDue{
		Schema: MergeDueSchema, Project: "demo", PrNumber: 8,
		HeadSHA: "head8", PendingID: "pending-delete", Deadline: deadline.Format(time.RFC3339),
	}
	ref, err := PublishMergeDue(ctx, jss, prefix, due, deadline)
	if err != nil {
		t.Fatalf("PublishMergeDue: %v", err)
	}
	if err := DeleteScheduledMessage(ctx, jss, ref); err != nil {
		t.Fatalf("DeleteScheduledMessage: %v", err)
	}
	// Deleting an already-deleted/missing message is idempotent and benign.
	if err := DeleteScheduledMessage(ctx, jss, ref); err != nil {
		t.Fatalf("DeleteScheduledMessage second call: %v", err)
	}
	if err := DeleteScheduledMessage(ctx, jss, ScheduleRef{}); err != nil {
		t.Fatalf("DeleteScheduledMessage empty ref: %v", err)
	}
	if wait := time.Until(deadline.Add(2 * time.Second)); wait > 0 {
		time.Sleep(wait)
	}
	msg, err := cons.Next(jetstream.FetchMaxWait(500 * time.Millisecond))
	if err == nil {
		t.Fatalf("unexpected scheduled delivery after delete: subject=%s data=%s", msg.Subject(), string(msg.Data()))
	}
}
