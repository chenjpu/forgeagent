package control

import (
	"context"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
)

// ListConfigRevisions returns sanitized summaries of the newest immutable
// platform configuration snapshots. Configuration history includes worker
// assignments, so it is restricted to admin and owner; NATS-only backends
// report available=false.
func (h *connectService) ListConfigRevisions(ctx context.Context, req *v1.ListConfigRevisionsRequest) (*v1.ListConfigRevisionsResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	backend, ok := h.s.backend.(ConfigRevisionBackend)
	if !ok {
		return &v1.ListConfigRevisionsResponse{Available: false}, nil
	}
	rows, err := backend.QueryConfigRevisions(clampLimit(req.GetLimit(), 50, 200))
	if err != nil {
		// Never echo driver/snapshot contents: they may include credentials.
		h.s.logf("control: list config revisions failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list config revisions")
	}
	resp := &v1.ListConfigRevisionsResponse{Available: true}
	for _, row := range rows {
		rev := &v1.ConfigRevision{Revision: row.Revision, UpdatedAt: row.UpdatedAt}
		for _, p := range row.Projects {
			rev.Projects = append(rev.Projects, &v1.ConfigRevisionProject{
				Id: p.ID, Name: p.Name, Repo: p.Repo, BotUsername: p.BotUsername,
				Agent: p.Agent, Model: p.Model, Paused: p.Paused,
				TokenSet: p.TokenSet, BotTokenSet: p.BotTokenSet, WebhookSecretSet: p.WebhookSecretSet,
			})
		}
		for _, w := range row.Workers {
			rev.Workers = append(rev.Workers, &v1.ConfigRevisionWorker{
				WorkerId: w.WorkerID, Model: w.Model, Role: w.Role,
				Projects: append([]string(nil), w.Projects...),
			})
		}
		resp.Revisions = append(resp.Revisions, rev)
	}
	return resp, nil
}
