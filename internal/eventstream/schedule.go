package eventstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// MergeDueSchema is the payload schema for scheduled merge-due wake-ups.
	MergeDueSchema = "forgeagent.merge_due.v1"
	// scheduleMaxAge retains scheduled source messages and due wake-ups long
	// enough for the maximum supported 24h auto-merge delay plus buffer.
	scheduleMaxAge = 7 * 24 * time.Hour
)

// MergeDue is the payload delivered by NATS message scheduling at the
// auto-merge deadline. It is only a wake-up hint: workers re-read
// ResourceState.MergePending and re-run all deterministic merge guards.
type MergeDue struct {
	Schema    string `json:"schema"`
	Project   string `json:"project"`
	PrNumber  int    `json:"pr_number"`
	HeadSHA   string `json:"head_sha"`
	PendingID string `json:"pending_id"`
	Deadline  string `json:"deadline"`
}

// Validate checks required scheduled merge-due fields.
func (d MergeDue) Validate() error {
	if d.Schema != MergeDueSchema {
		return fmt.Errorf("unsupported merge due schema %q", d.Schema)
	}
	if !projectIDValid(d.Project) {
		return fmt.Errorf("invalid merge due project %q", d.Project)
	}
	if d.PrNumber <= 0 {
		return fmt.Errorf("invalid merge due pr_number %d", d.PrNumber)
	}
	if strings.TrimSpace(d.HeadSHA) == "" {
		return errors.New("merge due head_sha is required")
	}
	if strings.TrimSpace(d.PendingID) == "" {
		return errors.New("merge due pending_id is required")
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(d.Deadline)); err != nil {
		return fmt.Errorf("invalid merge due deadline %q", d.Deadline)
	}
	return nil
}

func projectIDValid(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return s[0] >= 'a' && s[0] <= 'z' || s[0] >= '0' && s[0] <= '9'
}

// ScheduleStreamName returns the dedicated JetStream message-scheduling stream.
func ScheduleStreamName(prefix string) string {
	return "FORGEAGENT_" + NormalizePrefix(prefix) + "_SCHED"
}

// ScheduleSubjectFilter is the wildcard captured by the schedule stream.
func ScheduleSubjectFilter(prefix string) string {
	return "sched." + NormalizePrefix(prefix) + ".>"
}

// MergeDueSourceSubject is the subject of the scheduled source message.
func MergeDueSourceSubject(prefix, project, pendingID string) string {
	return fmt.Sprintf("sched.%s.src.%s.%s", NormalizePrefix(prefix), project, pendingID)
}

// MergeDueTargetSubject is the subject where the scheduler publishes the
// wake-up message at the deadline.
func MergeDueTargetSubject(prefix, project string, number int) string {
	return fmt.Sprintf("sched.%s.gitea.%s.pr.%d.merge.due", NormalizePrefix(prefix), project, number)
}

// MergeDueFilterSubject is the durable schedule consumer filter for one project.
func MergeDueFilterSubject(prefix, project string) string {
	return fmt.Sprintf("sched.%s.gitea.%s.pr.>", NormalizePrefix(prefix), project)
}

// ScheduleConsumerName returns the deterministic durable consumer name for a
// project's PR merge-due wake-ups.
func ScheduleConsumerName(prefix, project string) string {
	raw := fmt.Sprintf("sched_%s_%s_pr", NormalizePrefix(prefix), project)
	if len(raw) <= consumerNameMaxSize {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return raw[:consumerNameMaxSize-17] + "_" + hex.EncodeToString(sum[:8])
}

// EnsureScheduleStream creates or updates the dedicated scheduling stream.
// NATS message scheduling requires AllowMsgSchedules and rollup support.
func EnsureScheduleStream(ctx context.Context, js jetstream.JetStream, cfg Config) error {
	if js == nil {
		return errors.New("jetstream context is nil")
	}
	cfg = cfg.normalized()
	_, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:              ScheduleStreamName(cfg.Prefix),
		Subjects:          []string{ScheduleSubjectFilter(cfg.Prefix)},
		Retention:         jetstream.LimitsPolicy,
		MaxAge:            scheduleMaxAge,
		Storage:           jetstream.FileStorage,
		Discard:           jetstream.DiscardOld,
		AllowMsgSchedules: true,
		AllowRollup:       true,
	})
	if err != nil {
		return fmt.Errorf("ensure schedule stream %s: %w", ScheduleStreamName(cfg.Prefix), err)
	}
	return nil
}

// EnsureScheduleConsumer creates or updates the durable pull consumer for one
// project's merge-due target messages.
func EnsureScheduleConsumer(ctx context.Context, js jetstream.JetStream, cfg Config, project string) (name, filter string, err error) {
	if js == nil {
		return "", "", errors.New("jetstream context is nil")
	}
	cfg = cfg.normalized()
	name = ScheduleConsumerName(cfg.Prefix, project)
	filter = MergeDueFilterSubject(cfg.Prefix, project)
	_, err = js.CreateOrUpdateConsumer(ctx, ScheduleStreamName(cfg.Prefix), jetstream.ConsumerConfig{
		Durable:       name,
		FilterSubject: filter,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       cfg.AckWait,
		MaxDeliver:    cfg.MaxDeliver,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		ReplayPolicy:  jetstream.ReplayInstantPolicy,
	})
	if err != nil {
		return "", "", fmt.Errorf("ensure schedule consumer %s/%s: %w", ScheduleStreamName(cfg.Prefix), name, err)
	}
	return name, filter, nil
}

// PublishMergeDue publishes one NATS-scheduled wake-up message for the given
// deadline. The source message is stored in the dedicated schedule stream and
// NATS republishes its payload to the target subject at the deadline.
func PublishMergeDue(ctx context.Context, js jetstream.JetStream, prefix string, due MergeDue, deadline time.Time) error {
	if js == nil {
		return errors.New("jetstream context is nil")
	}
	if err := due.Validate(); err != nil {
		return err
	}
	if deadline.IsZero() {
		deadline = time.Now().UTC()
	}
	raw, err := json.Marshal(due)
	if err != nil {
		return fmt.Errorf("encode merge due: %w", err)
	}
	source := MergeDueSourceSubject(prefix, due.Project, due.PendingID)
	target := MergeDueTargetSubject(prefix, due.Project, due.PrNumber)
	_, err = js.Publish(ctx, source, raw,
		jetstream.WithScheduleAt(deadline.UTC()),
		jetstream.WithScheduleTarget(target),
	)
	if err != nil {
		return fmt.Errorf("publish scheduled merge due %s -> %s: %w", source, target, err)
	}
	return nil
}

// ParseMergeDue decodes and validates a scheduled merge-due payload.
func ParseMergeDue(raw []byte) (MergeDue, error) {
	var due MergeDue
	if err := json.Unmarshal(raw, &due); err != nil {
		return MergeDue{}, fmt.Errorf("decode merge due: %w", err)
	}
	if err := due.Validate(); err != nil {
		return MergeDue{}, err
	}
	return due, nil
}
