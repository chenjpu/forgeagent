package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/state"
)

func (s *Server) ensureBootstrapOwner() error {
	users, err := s.backend.ListUsers()
	if err != nil {
		return fmt.Errorf("list users: %w", err)
	}
	if len(users) > 0 {
		return nil
	}
	username := auth.NormalizeUsername(s.cfg.AdminUser)
	if username == "" {
		username = "admin"
	}
	password := s.cfg.AdminPasswordValue()
	if strings.TrimSpace(password) == "" {
		return errors.New("bootstrap admin password is empty")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash bootstrap password: %w", err)
	}
	now := s.now().UTC().Format(time.RFC3339)
	user := state.UserAccount{
		Username: username, DisplayName: username, PasswordHash: hash,
		Role: string(auth.RoleOwner), CreatedAt: now, UpdatedAt: now, CreatedBy: "bootstrap",
	}
	if err := s.backend.PutUser(user); err != nil {
		return fmt.Errorf("seed default owner: %w", err)
	}
	s.logf("control: created default owner account username=%s (change the default password after login)", username)
	return nil
}

func (s *Server) authenticate(r *http.Request) (auth.Principal, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) > 7 && strings.EqualFold(header[:7], "Bearer ") {
		token := strings.TrimSpace(header[7:])
		if token == "" {
			return auth.Principal{}, false
		}
		key := auth.HashSessionToken(token)
		rec, found, err := s.backend.GetSession(key)
		if err != nil || !found {
			return auth.Principal{}, false
		}
		u, ok, err := s.backend.GetUser(rec.Username)
		if err != nil || !ok || u.Disabled {
			return auth.Principal{}, false
		}
		role, ok := auth.ParseRole(u.Role)
		if !ok {
			return auth.Principal{}, false
		}
		return auth.Principal{
			Username: u.Username, DisplayName: u.DisplayName, Role: role,
			Method: "session", SessionHash: key,
		}, true
	}
	username, password, ok := r.BasicAuth()
	if !ok {
		return auth.Principal{}, false
	}
	u, found, err := s.backend.GetUser(auth.NormalizeUsername(username))
	if err != nil || !found || u.Disabled {
		return auth.Principal{}, false
	}
	if !auth.VerifyPassword(u.PasswordHash, password) {
		return auth.Principal{}, false
	}
	role, ok := auth.ParseRole(u.Role)
	if !ok {
		return auth.Principal{}, false
	}
	return auth.Principal{Username: u.Username, DisplayName: u.DisplayName, Role: role, Method: "basic"}, true
}

func isPublicConnectPath(path string) bool {
	switch path {
	case "/forgeagent.v1.AuthService/Login",
		"/forgeagent.v1.SystemService/Health",
		"/forgeagent.v1.WorkerService/Bootstrap",
		"/forgeagent.v1.WorkerService/ReportUsage",
		"/forgeagent.v1.WorkerService/AdmitProjectGuard",
		"/forgeagent.v1.WorkerService/ReleaseProjectGuard",
		"/forgeagent.v1.WorkerService/RecordProjectGuardSuccess",
		"/forgeagent.v1.WorkerService/RecordProjectGuardFailure":
		return true
	default:
		return false
	}
}

// restAllowed enforces roles for the legacy REST compatibility endpoints.
// ConnectRPC handlers enforce their own role requirements; this map keeps the
// old /api/* surface from bypassing RBAC.
func restAllowed(role auth.Role, method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return auth.HasAtLeast(role, auth.RoleViewer)
	}
	switch {
	case path == "/api/projects" || strings.HasPrefix(path, "/api/projects/"):
		if strings.HasSuffix(path, "/webhook") {
			return auth.HasAtLeast(role, auth.RoleAdmin)
		}
		if method == http.MethodDelete {
			return auth.HasAtLeast(role, auth.RoleOwner)
		}
		return auth.HasAtLeast(role, auth.RoleAdmin)
	case strings.HasPrefix(path, "/api/workers/"):
		return auth.HasAtLeast(role, auth.RoleOperator)
	case strings.HasPrefix(path, "/api/dlq/") && strings.HasSuffix(path, "/replay"):
		return auth.HasAtLeast(role, auth.RoleOperator)
	case strings.HasPrefix(path, "/api/dlq/") && method == http.MethodDelete:
		return auth.HasAtLeast(role, auth.RoleOperator)
	case path == "/api/replay", path == "/api/resources/reset-session":
		return auth.HasAtLeast(role, auth.RoleOperator)
	default:
		return auth.HasAtLeast(role, auth.RoleAdmin)
	}
}

func principalFromCTX(ctx context.Context) (auth.Principal, error) {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return auth.Principal{}, connectErr(connect.CodeUnauthenticated, "authentication required")
	}
	return p, nil
}

func requireRole(ctx context.Context, required auth.Role) (auth.Principal, error) {
	p, err := principalFromCTX(ctx)
	if err != nil {
		return auth.Principal{}, err
	}
	if !auth.HasAtLeast(p.Role, required) {
		return auth.Principal{}, connectErr(connect.CodePermissionDenied, "insufficient permissions")
	}
	return p, nil
}

func userInfo(u state.UserAccount) *v1.UserInfo {
	return &v1.UserInfo{
		Username: u.Username, DisplayName: u.DisplayName, Role: u.Role,
	}
}

func userProto(u state.UserAccount) *v1.User {
	return &v1.User{
		Username: u.Username, DisplayName: u.DisplayName, Role: u.Role,
		Disabled: u.Disabled, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
	}
}

func validUsername(username string) bool {
	if len(username) < 2 || len(username) > 64 {
		return false
	}
	for i, r := range username {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			continue
		}
		if i > 0 && (r == '_' || r == '-' || r == '.') {
			continue
		}
		return false
	}
	return true
}

// audit records a control-plane mutation when the backend has an audit sink.
// Auditing is best-effort: a failed audit insert is logged but does not undo
// an already-applied mutation. Detail must never contain credentials/secrets.
func (s *Server) audit(ctx context.Context, action, resource, detail string) {
	sink, ok := s.backend.(AuditBackend)
	if !ok {
		return
	}
	actor := "system"
	if p, ok := auth.PrincipalFromContext(ctx); ok && p.Username != "" {
		actor = p.Username
	}
	if err := sink.AddAudit(actor, action, resource, detail); err != nil {
		s.logf("control: audit action=%s resource=%s actor=%s failed: %v", action, resource, actor, err)
	}
}

func (s *Server) countEnabledOwners() (int, []state.UserAccount, error) {
	users, err := s.backend.ListUsers()
	if err != nil {
		return 0, nil, err
	}
	n := 0
	for _, u := range users {
		if !u.Disabled && u.Role == string(auth.RoleOwner) {
			n++
		}
	}
	return n, users, nil
}
