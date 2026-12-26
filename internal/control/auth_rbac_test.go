package control

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func rpcCall(t *testing.T, baseURL, procedure, authHeader string, body any) (*http.Response, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+procedure, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data := new(bytes.Buffer)
	_, _ = data.ReadFrom(resp.Body)
	return resp, data.Bytes()
}

func expectConnectCode(t *testing.T, resp *http.Response, body []byte, code string) {
	t.Helper()
	if !strings.Contains(string(body), `"code":"`+code+`"`) {
		t.Fatalf("expected Connect code %q, got HTTP %d body=%s", code, resp.StatusCode, body)
	}
}

func loginTestUser(t *testing.T, baseURL, username, password string) string {
	t.Helper()
	resp, body := rpcCall(t, baseURL, "/forgeagent.v1.AuthService/Login", "", map[string]any{
		"username": username, "password": password,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("login %s = %d %s", username, resp.StatusCode, body)
	}
	var out struct {
		Token string `json:"token"`
		User  struct {
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Token == "" {
		t.Fatalf("login %s returned no token: %s", username, body)
	}
	return out.Token
}

func TestControlDefaultOwnerLoginUsersAndRBAC(t *testing.T) {
	mem := newMemBackend()
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// First startup seeds the configured default owner account.
	owner, ok, err := mem.GetUser("admin")
	if err != nil || !ok || owner.Role != "owner" || owner.PasswordHash == "test-password" {
		t.Fatalf("bootstrap owner = %+v ok=%v err=%v", owner, ok, err)
	}
	ownerToken := loginTestUser(t, ts.URL, "admin", "test-password")
	ownerAuth := "Bearer " + ownerToken
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", ownerAuth, map[string]any{})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"role":"owner"`) {
		t.Fatalf("owner me = %d %s", resp.StatusCode, body)
	}
	// Wrong password is generic; no token issued.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Login", "", map[string]any{
		"username": "admin", "password": "wrong-password",
	})
	expectConnectCode(t, resp, body, "unauthenticated")
	if strings.Contains(string(body), "wrong-password") {
		t.Fatalf("login error reflected password: %s", body)
	}
	// A second NewServer on a non-empty user store must not recreate/overwrite.
	if _, err := NewServer(&Config{AdminUser: "other", adminPassword: "other-password", WebhookBaseURL: "http://relay.local"}, mem, &fakePublisher{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := mem.GetUser("other"); ok {
		t.Fatal("bootstrap must not add another owner when users already exist")
	}

	// Owner creates viewer/operator/admin accounts.
	create := func(username, role, password string) {
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", ownerAuth, map[string]any{
			"username": username, "displayName": strings.ToUpper(username[:1]) + username[1:], "password": password, "role": role,
		})
		if resp.StatusCode != 200 || !strings.Contains(string(body), `"role":"`+role+`"`) {
			t.Fatalf("create %s/%s = %d %s", username, role, resp.StatusCode, body)
		}
		if strings.Contains(string(body), password) || strings.Contains(string(body), "password_hash") {
			t.Fatalf("create user leaked password: %s", body)
		}
	}
	create("viewer1", "viewer", "viewer-pass-1")
	create("operator1", "operator", "operator-pass-1")
	create("admin1", "admin", "admin-pass-1")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", ownerAuth, map[string]any{
		"username": "viewer1", "password": "viewer-pass-1", "role": "viewer",
	})
	expectConnectCode(t, resp, body, "already_exists")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", ownerAuth, map[string]any{
		"username": "bad", "password": "short", "role": "viewer",
	})
	expectConnectCode(t, resp, body, "invalid_argument")

	viewerToken := loginTestUser(t, ts.URL, "viewer1", "viewer-pass-1")
	operatorToken := loginTestUser(t, ts.URL, "operator1", "operator-pass-1")
	adminToken := loginTestUser(t, ts.URL, "admin1", "admin-pass-1")
	viewerAuth := "Bearer " + viewerToken
	operatorAuth := "Bearer " + operatorToken
	adminAuth := "Bearer " + adminToken

	// Viewer can read but cannot mutate or manage users.
	resp, _ = rpcCall(t, ts.URL, "/forgeagent.v1.SystemService/GetOverview", viewerAuth, map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("viewer overview = %d", resp.StatusCode)
	}
	// NATS-only mode reports usage querying as unavailable instead of failing.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UsageService/ListUsage", viewerAuth, map[string]any{})
	if resp.StatusCode != 200 || strings.Contains(string(body), `"available":true`) {
		t.Fatalf("viewer usage = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", viewerAuth, map[string]any{
		"project": map[string]any{"id": "demo", "giteaUrl": "http://127.0.0.1:1", "repo": "o/r", "token": "op", "webhookSecret": "sec"},
	})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.EventService/ReplayEvent", viewerAuth, map[string]any{"project": "demo", "number": 1})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/ListUsers", viewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", viewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", viewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")

	// Admin can manage projects but cannot delete projects or manage users.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", adminAuth, map[string]any{
		"project": map[string]any{"id": "demo", "name": "Demo", "giteaUrl": "http://127.0.0.1:1", "repo": "o/r", "token": "op", "webhookSecret": "sec"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("admin put project = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/DeleteProject", adminAuth, map[string]any{"id": "demo"})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/ListUsers", adminAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	// NATS-only mode reports audit querying as unavailable instead of failing.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", adminAuth, map[string]any{})
	if resp.StatusCode != 200 || strings.Contains(string(body), `"available":true`) {
		t.Fatalf("admin audit = %d %s", resp.StatusCode, body)
	}
	// Same for platform configuration history.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", adminAuth, map[string]any{})
	if resp.StatusCode != 200 || strings.Contains(string(body), `"available":true`) {
		t.Fatalf("admin config revisions = %d %s", resp.StatusCode, body)
	}

	// Operator can replay/reset but cannot change project configuration.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.EventService/ReplayEvent", operatorAuth, map[string]any{"project": "demo", "number": 1})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"published"`) {
		t.Fatalf("operator replay = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.StateService/ResetSession", operatorAuth, map[string]any{"project": "demo", "domain": "issue", "number": 1})
	if resp.StatusCode != 200 {
		t.Fatalf("operator reset session = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", operatorAuth, map[string]any{
		"project": map[string]any{"id": "other", "giteaUrl": "http://127.0.0.1:1", "repo": "o/r", "token": "op", "webhookSecret": "sec"},
	})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/ListUsers", operatorAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", operatorAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", operatorAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")

	// Owner is the only role that can manage users; last enabled owner is protected.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/ListUsers", ownerAuth, map[string]any{})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"viewer1"`) || strings.Contains(string(body), "password_hash") {
		t.Fatalf("owner list users = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/UpdateUser", ownerAuth, map[string]any{
		"username": "admin", "displayName": "Admin", "role": "viewer",
	})
	expectConnectCode(t, resp, body, "failed_precondition")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/DeleteUser", ownerAuth, map[string]any{"username": "admin"})
	expectConnectCode(t, resp, body, "failed_precondition")

	// Disabling or resetting password revokes existing sessions.
	viewerResp, viewerBody := rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", viewerAuth, map[string]any{})
	if viewerResp.StatusCode != 200 || !strings.Contains(string(viewerBody), `"role":"viewer"`) {
		t.Fatalf("viewer me = %d %s", viewerResp.StatusCode, viewerBody)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/UpdateUser", ownerAuth, map[string]any{
		"username": "viewer1", "displayName": "Viewer 1", "role": "viewer", "disabled": true,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("disable viewer = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", viewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "unauthenticated")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Login", "", map[string]any{"username": "viewer1", "password": "viewer-pass-1"})
	expectConnectCode(t, resp, body, "unauthenticated")
	// Re-enable with a new password.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/UpdateUser", ownerAuth, map[string]any{
		"username": "viewer1", "displayName": "Viewer 1", "role": "viewer", "disabled": false, "password": "new-viewer-pass-1",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("reset viewer password = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Login", "", map[string]any{"username": "viewer1", "password": "viewer-pass-1"})
	expectConnectCode(t, resp, body, "unauthenticated")
	newViewerToken := loginTestUser(t, ts.URL, "viewer1", "new-viewer-pass-1")
	newViewerAuth := "Bearer " + newViewerToken

	// Logout revokes only the current session token.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Logout", newViewerAuth, map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("logout = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", newViewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "unauthenticated")

	// Self-service password change verifies old password, revokes sessions.
	opToken2 := loginTestUser(t, ts.URL, "operator1", "operator-pass-1")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/ChangePassword", "Bearer "+opToken2, map[string]any{
		"oldPassword": "wrong", "newPassword": "operator-new-pass-1",
	})
	expectConnectCode(t, resp, body, "invalid_argument")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/ChangePassword", "Bearer "+opToken2, map[string]any{
		"oldPassword": "operator-pass-1", "newPassword": "operator-new-pass-1",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("change password = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", "Bearer "+opToken2, map[string]any{})
	expectConnectCode(t, resp, body, "unauthenticated")
	loginTestUser(t, ts.URL, "operator1", "operator-new-pass-1")

	// Deleting a user revokes access and makes login fail.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UserService/DeleteUser", ownerAuth, map[string]any{"username": "admin1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"deleted":"admin1"`) {
		t.Fatalf("delete admin1 = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AuthService/Me", adminAuth, map[string]any{})
	expectConnectCode(t, resp, body, "unauthenticated")

	// Legacy REST remains protected and honors roles (Basic Auth + Bearer).
	if resp, _ := doReq(t, "GET", ts.URL+"/api/overview", nil, true); resp.StatusCode != 200 {
		t.Fatalf("legacy owner basic overview = %d", resp.StatusCode)
	}
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/projects/demo", strings.NewReader(`{"id":"demo"}`))
	putReq.SetBasicAuth("operator1", "operator-new-pass-1")
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusForbidden {
		t.Fatalf("legacy REST operator PUT = %d, want 403", putResp.StatusCode)
	}
}
