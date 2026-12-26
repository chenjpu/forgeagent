package control

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/state"
)

// ---- AuthService ----

func (h *connectService) Login(_ context.Context, req *v1.LoginRequest) (*v1.LoginResponse, error) {
	s := h.s
	username := auth.NormalizeUsername(req.GetUsername())
	password := req.GetPassword()
	if username == "" || password == "" {
		return nil, connectErr(connect.CodeUnauthenticated, "invalid username or password")
	}
	u, found, err := s.backend.GetUser(username)
	if err != nil {
		s.logf("control: login lookup failed username=%s: %v", username, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to verify credentials")
	}
	if !found || u.Disabled || !auth.VerifyPassword(u.PasswordHash, password) {
		return nil, connectErr(connect.CodeUnauthenticated, "invalid username or password")
	}
	role, ok := auth.ParseRole(u.Role)
	if !ok {
		return nil, connectErr(connect.CodeUnauthenticated, "invalid username or password")
	}
	token, key, err := auth.NewSessionToken()
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to create session")
	}
	expires := s.now().Add(auth.SessionTTL).UTC().Format(time.RFC3339)
	if err := s.backend.PutSession(key, state.SessionRecord{Username: u.Username, ExpiresAt: expires}); err != nil {
		s.logf("control: persist session failed username=%s: %v", u.Username, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to create session")
	}
	s.logf("control: user %s logged in role=%s", u.Username, role)
	return &v1.LoginResponse{Token: token, ExpiresAt: expires, User: userInfo(u)}, nil
}

func (h *connectService) Logout(ctx context.Context, _ *v1.LogoutRequest) (*v1.LogoutResponse, error) {
	p, err := principalFromCTX(ctx)
	if err != nil {
		return nil, err
	}
	if p.SessionHash != "" {
		if derr := h.s.backend.DeleteSession(p.SessionHash); derr != nil {
			h.s.logf("control: logout delete session failed username=%s: %v", p.Username, derr)
		}
	}
	h.s.logf("control: user %s logged out method=%s", p.Username, p.Method)
	return &v1.LogoutResponse{}, nil
}

func (h *connectService) Me(ctx context.Context, _ *v1.MeRequest) (*v1.MeResponse, error) {
	p, err := requireRole(ctx, auth.RoleViewer)
	if err != nil {
		return nil, err
	}
	return &v1.MeResponse{User: &v1.UserInfo{
		Username: p.Username, DisplayName: p.DisplayName, Role: string(p.Role),
	}}, nil
}

func (h *connectService) ChangePassword(ctx context.Context, req *v1.ChangePasswordRequest) (*v1.ChangePasswordResponse, error) {
	s := h.s
	p, err := requireRole(ctx, auth.RoleViewer)
	if err != nil {
		return nil, err
	}
	u, found, err := s.backend.GetUser(p.Username)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load user")
	}
	if !found || u.Disabled {
		return nil, connectErr(connect.CodeUnauthenticated, "authentication required")
	}
	if !auth.VerifyPassword(u.PasswordHash, req.GetOldPassword()) {
		return nil, connectErr(connect.CodeInvalidArgument, "current password is incorrect")
	}
	if err := auth.ValidatePassword(req.GetNewPassword()); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	hash, err := auth.HashPassword(req.GetNewPassword())
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to update password")
	}
	u.PasswordHash = hash
	u.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	if err := s.backend.PutUser(u); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to update password")
	}
	if err := s.backend.DeleteUserSessions(u.Username); err != nil {
		s.logf("control: revoke sessions after password change failed username=%s: %v", u.Username, err)
	}
	s.audit(ctx, "user.change_password", "user:"+u.Username, "sessions_revoked=true")
	s.logf("control: user %s changed password", u.Username)
	return &v1.ChangePasswordResponse{}, nil
}

// ---- UserService (owner only) ----

func (h *connectService) ListUsers(ctx context.Context, _ *v1.ListUsersRequest) (*v1.ListUsersResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOwner); err != nil {
		return nil, err
	}
	users, err := h.s.backend.ListUsers()
	if err != nil {
		h.s.logf("control: list users failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list users")
	}
	resp := &v1.ListUsersResponse{}
	for _, u := range users {
		resp.Users = append(resp.Users, userProto(u))
	}
	return resp, nil
}

func (h *connectService) CreateUser(ctx context.Context, req *v1.CreateUserRequest) (*v1.CreateUserResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleOwner)
	if err != nil {
		return nil, err
	}
	username := auth.NormalizeUsername(req.GetUsername())
	if !validUsername(username) {
		return nil, connectErr(connect.CodeInvalidArgument, "username must be 2-64 lowercase letters, digits, '_', '-' or '.'")
	}
	role, ok := auth.ParseRole(req.GetRole())
	if !ok {
		return nil, connectErr(connect.CodeInvalidArgument, "role must be owner, admin, operator or viewer")
	}
	if err := auth.ValidatePassword(req.GetPassword()); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if _, exists, err := s.backend.GetUser(username); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to check username")
	} else if exists {
		return nil, connectErr(connect.CodeAlreadyExists, "username already exists")
	}
	hash, err := auth.HashPassword(req.GetPassword())
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to hash password")
	}
	now := s.now().UTC().Format(time.RFC3339)
	displayName := auth.NormalizeDisplayName(req.GetDisplayName())
	if displayName == "" {
		displayName = username
	}
	user := state.UserAccount{
		Username: username, DisplayName: displayName, PasswordHash: hash,
		Role: string(role), CreatedAt: now, UpdatedAt: now, CreatedBy: actor.Username,
	}
	if err := s.backend.PutUser(user); err != nil {
		s.logf("control: create user %s failed: %v", username, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to create user")
	}
	s.audit(ctx, "user.create", "user:"+username, "role="+string(role))
	s.logf("control: user %s created by=%s role=%s", username, actor.Username, role)
	return &v1.CreateUserResponse{User: userProto(user)}, nil
}

func (h *connectService) UpdateUser(ctx context.Context, req *v1.UpdateUserRequest) (*v1.UpdateUserResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleOwner)
	if err != nil {
		return nil, err
	}
	username := auth.NormalizeUsername(req.GetUsername())
	u, found, err := s.backend.GetUser(username)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load user")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "user not found")
	}
	role, ok := auth.ParseRole(req.GetRole())
	if !ok {
		return nil, connectErr(connect.CodeInvalidArgument, "role must be owner, admin, operator or viewer")
	}
	wasEnabledOwner := !u.Disabled && u.Role == string(auth.RoleOwner)
	willBeEnabledOwner := !req.GetDisabled() && role == auth.RoleOwner
	if wasEnabledOwner && !willBeEnabledOwner {
		owners, _, err := s.countEnabledOwners()
		if err != nil {
			return nil, connectErr(connect.CodeUnavailable, "failed to count owners")
		}
		if owners <= 1 {
			return nil, connectErr(connect.CodeFailedPrecondition, "at least one enabled owner is required")
		}
	}
	passwordChanged := false
	if req.GetPassword() != "" {
		if err := auth.ValidatePassword(req.GetPassword()); err != nil {
			return nil, connectErr(connect.CodeInvalidArgument, err.Error())
		}
		hash, err := auth.HashPassword(req.GetPassword())
		if err != nil {
			return nil, connectErr(connect.CodeInternal, "failed to hash password")
		}
		u.PasswordHash = hash
		passwordChanged = true
	}
	changedAccess := passwordChanged || u.Role != string(role) || u.Disabled != req.GetDisabled()
	u.DisplayName = auth.NormalizeDisplayName(req.GetDisplayName())
	if u.DisplayName == "" {
		u.DisplayName = username
	}
	u.Role = string(role)
	u.Disabled = req.GetDisabled()
	u.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	if err := s.backend.PutUser(u); err != nil {
		s.logf("control: update user %s failed: %v", username, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to update user")
	}
	if changedAccess {
		if err := s.backend.DeleteUserSessions(username); err != nil {
			s.logf("control: revoke sessions for %s failed: %v", username, err)
		}
	}
	s.audit(ctx, "user.update", "user:"+username, fmt.Sprintf("role=%s disabled=%t password_changed=%t sessions_revoked=%t", role, u.Disabled, passwordChanged, changedAccess))
	s.logf("control: user %s updated by=%s role=%s disabled=%t password_changed=%t", username, actor.Username, role, u.Disabled, passwordChanged)
	return &v1.UpdateUserResponse{User: userProto(u)}, nil
}

func (h *connectService) DeleteUser(ctx context.Context, req *v1.DeleteUserRequest) (*v1.DeleteUserResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleOwner)
	if err != nil {
		return nil, err
	}
	username := auth.NormalizeUsername(req.GetUsername())
	if username == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "username is required")
	}
	u, found, err := s.backend.GetUser(username)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load user")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "user not found")
	}
	if !u.Disabled && u.Role == string(auth.RoleOwner) {
		owners, _, err := s.countEnabledOwners()
		if err != nil {
			return nil, connectErr(connect.CodeUnavailable, "failed to count owners")
		}
		if owners <= 1 {
			return nil, connectErr(connect.CodeFailedPrecondition, "at least one enabled owner is required")
		}
	}
	if err := s.backend.DeleteUser(username); err != nil {
		s.logf("control: delete user %s failed: %v", username, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to delete user")
	}
	if err := s.backend.DeleteUserSessions(username); err != nil {
		s.logf("control: revoke sessions for deleted user %s failed: %v", username, err)
	}
	s.audit(ctx, "user.delete", "user:"+username, "")
	s.logf("control: user %s deleted by=%s", username, actor.Username)
	return &v1.DeleteUserResponse{Deleted: username}, nil
}
