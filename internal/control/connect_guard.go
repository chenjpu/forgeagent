package control

import (
	"context"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	guardProjectMaxLen     = 128
	guardResourceKeyMaxLen = 512
	guardDeliveryMaxLen    = 256
	guardSlotIDMaxLen      = 512
	guardSlotTTLDefault    = 10 * time.Minute
	guardSlotTTLMax        = 24 * time.Hour
)

func guardPolicyFromProto(in *v1.Guardrails) (state.ProjectGuardPolicy, error) {
	raw := guardrailsFromProto(in)
	if raw == nil {
		return state.ProjectGuardPolicy{}, errors.New("policy is required")
	}
	norm, err := settings.NormalizeGuardrails(raw)
	if err != nil {
		return state.ProjectGuardPolicy{}, err
	}
	if norm == nil || norm.Disable {
		return state.ProjectGuardPolicy{}, errors.New("policy must be enabled")
	}
	minInterval, err := time.ParseDuration(norm.MinTriggerInterval)
	if err != nil {
		return state.ProjectGuardPolicy{}, errors.New("invalid min_trigger_interval")
	}
	cooldown, err := time.ParseDuration(norm.Cooldown)
	if err != nil {
		return state.ProjectGuardPolicy{}, errors.New("invalid cooldown")
	}
	return state.ProjectGuardPolicy{
		MaxConcurrent:      norm.MaxConcurrentTurns,
		MinTriggerInterval: minInterval,
		MaxPerMinute:       norm.MaxTriggersPerMinute,
		MaxPerDay:          norm.MaxTriggersPerDay,
		MaxFailures:        norm.MaxConsecutiveFailures,
		Cooldown:           cooldown,
	}, nil
}

// guardBackend authenticates the worker bearer token and returns the
// DB-backed guard store capability. It returns nil when the control plane is
// running in NATS-only mode.
func (h *connectService) guardBackend(ctx context.Context, workerID, action string) (ProjectGuardBackend, error) {
	if _, err := h.authenticateWorker(ctx, workerID, action); err != nil {
		return nil, err
	}
	backend, ok := h.s.backend.(ProjectGuardBackend)
	if !ok || !backend.ProjectGuardsInDatabase() {
		return nil, nil
	}
	return backend, nil
}

func validateGuardProject(project string) error {
	if project == "" {
		return errors.New("project is required")
	}
	if len(project) > guardProjectMaxLen {
		return errors.New("project is too long")
	}
	return nil
}

// AdmitProjectGuard atomically checks the shared project policy and reserves a
// concurrency slot in the relational database. The control plane clock is
// authoritative.
func (h *connectService) AdmitProjectGuard(ctx context.Context, req *v1.AdmitProjectGuardRequest) (*v1.AdmitProjectGuardResponse, error) {
	backend, err := h.guardBackend(ctx, req.GetWorkerId(), "project guard admit")
	if err != nil {
		return nil, err
	}
	if backend == nil {
		return &v1.AdmitProjectGuardResponse{Available: false}, nil
	}
	project := strings.TrimSpace(req.GetProject())
	key := strings.TrimSpace(req.GetResourceKey())
	delivery := strings.TrimSpace(req.GetDelivery())
	if err := validateGuardProject(project); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if delivery == "" || len(delivery) > guardDeliveryMaxLen {
		return nil, connectErr(connect.CodeInvalidArgument, "delivery is required and must be shorter than 256 bytes")
	}
	if len(key) > guardResourceKeyMaxLen {
		return nil, connectErr(connect.CodeInvalidArgument, "resource key is too long")
	}
	policy, err := guardPolicyFromProto(req.GetPolicy())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid guardrails policy")
	}
	slotTTL := time.Duration(req.GetSlotTtlMs()) * time.Millisecond
	if slotTTL <= 0 {
		slotTTL = guardSlotTTLDefault
	}
	if slotTTL > guardSlotTTLMax {
		return nil, connectErr(connect.CodeInvalidArgument, "guardrail slot ttl is too long")
	}
	slotID, allowed, reason, err := backend.AdmitProjectGuard(project, key, delivery, policy, h.s.now(), slotTTL)
	if err != nil {
		h.s.logf("control: admit project guard failed worker=%s project=%s: %v", req.GetWorkerId(), project, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to admit project guard")
	}
	return &v1.AdmitProjectGuardResponse{
		Available: true, SlotId: slotID, Allowed: allowed, Reason: reason,
	}, nil
}

// ReleaseProjectGuard frees a concurrency slot owned by the authenticated
// worker's delivery.
func (h *connectService) ReleaseProjectGuard(ctx context.Context, req *v1.ReleaseProjectGuardRequest) (*v1.ReleaseProjectGuardResponse, error) {
	backend, err := h.guardBackend(ctx, req.GetWorkerId(), "project guard release")
	if err != nil {
		return nil, err
	}
	if backend == nil {
		return &v1.ReleaseProjectGuardResponse{Available: false}, nil
	}
	project := strings.TrimSpace(req.GetProject())
	slotID := strings.TrimSpace(req.GetSlotId())
	if err := validateGuardProject(project); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if len(slotID) > guardSlotIDMaxLen {
		return nil, connectErr(connect.CodeInvalidArgument, "slot id is too long")
	}
	if slotID != "" {
		if err := backend.ReleaseProjectGuard(project, slotID); err != nil {
			h.s.logf("control: release project guard failed worker=%s project=%s: %v", req.GetWorkerId(), project, err)
			return nil, connectErr(connect.CodeUnavailable, "failed to release project guard")
		}
	}
	return &v1.ReleaseProjectGuardResponse{Available: true}, nil
}

// RecordProjectGuardSuccess clears the shared failure counter for the project.
func (h *connectService) RecordProjectGuardSuccess(ctx context.Context, req *v1.RecordProjectGuardSuccessRequest) (*v1.RecordProjectGuardSuccessResponse, error) {
	backend, err := h.guardBackend(ctx, req.GetWorkerId(), "project guard success")
	if err != nil {
		return nil, err
	}
	if backend == nil {
		return &v1.RecordProjectGuardSuccessResponse{Available: false}, nil
	}
	project := strings.TrimSpace(req.GetProject())
	if err := validateGuardProject(project); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if err := backend.RecordProjectGuardSuccess(project); err != nil {
		h.s.logf("control: record project guard success failed worker=%s project=%s: %v", req.GetWorkerId(), project, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to record project guard success")
	}
	return &v1.RecordProjectGuardSuccessResponse{Available: true}, nil
}

// RecordProjectGuardFailure increments the shared failure counter and reports
// whether the project circuit breaker tripped.
func (h *connectService) RecordProjectGuardFailure(ctx context.Context, req *v1.RecordProjectGuardFailureRequest) (*v1.RecordProjectGuardFailureResponse, error) {
	backend, err := h.guardBackend(ctx, req.GetWorkerId(), "project guard failure")
	if err != nil {
		return nil, err
	}
	if backend == nil {
		return &v1.RecordProjectGuardFailureResponse{Available: false}, nil
	}
	project := strings.TrimSpace(req.GetProject())
	if err := validateGuardProject(project); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	maxFailures := int(req.GetMaxConsecutiveFailures())
	if maxFailures <= 0 || maxFailures > 1000 {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid max_consecutive_failures")
	}
	cooldown := time.Duration(req.GetCooldownMs()) * time.Millisecond
	if cooldown < 0 || cooldown > guardSlotTTLMax {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid cooldown")
	}
	tripped, err := backend.RecordProjectGuardFailure(project, h.s.now(), maxFailures, cooldown)
	if err != nil {
		h.s.logf("control: record project guard failure failed worker=%s project=%s: %v", req.GetWorkerId(), project, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to record project guard failure")
	}
	return &v1.RecordProjectGuardFailureResponse{Available: true, Tripped: tripped}, nil
}
