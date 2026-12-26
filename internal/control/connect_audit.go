package control

import (
	"context"
	"strings"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
)

// ListAudit returns persisted control-plane audit rows. Audit access is
// restricted to admin and owner; NATS-only backends report available=false.
func (h *connectService) ListAudit(ctx context.Context, req *v1.ListAuditRequest) (*v1.ListAuditResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	actor := strings.TrimSpace(req.GetActor())
	action := strings.TrimSpace(req.GetAction())
	if len(actor) > 128 || len(action) > 128 {
		return nil, connectErr(connect.CodeInvalidArgument, "audit filter is too long")
	}
	backend, ok := h.s.backend.(AuditQueryBackend)
	if !ok {
		return &v1.ListAuditResponse{Available: false}, nil
	}
	rows, err := backend.QueryAudit(AuditQuery{Actor: actor, Action: action}, clampLimit(req.GetLimit(), 100, 500))
	if err != nil {
		h.s.logf("control: list audit failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list audit records")
	}
	resp := &v1.ListAuditResponse{Available: true}
	for _, r := range rows {
		resp.Records = append(resp.Records, &v1.AuditRecord{
			Time: r.Time, Actor: r.Actor, Action: r.Action,
			Resource: r.Resource, Detail: r.Detail,
		})
	}
	return resp, nil
}
