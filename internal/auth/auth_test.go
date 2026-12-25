package auth

import "testing"

func TestRolesAndPasswordPolicy(t *testing.T) {
	owner, ok := ParseRole(" Owner ")
	if !ok || owner != RoleOwner {
		t.Fatalf("ParseRole owner = %q, %v", owner, ok)
	}
	if _, ok := ParseRole("root"); ok {
		t.Fatal("unknown role must be rejected")
	}
	if !HasAtLeast(RoleOwner, RoleAdmin) || !HasAtLeast(RoleAdmin, RoleOperator) ||
		!HasAtLeast(RoleOperator, RoleViewer) || HasAtLeast(RoleViewer, RoleOperator) {
		t.Fatal("role hierarchy is wrong")
	}
	if ValidatePassword("short") == nil {
		t.Fatal("short password must be rejected")
	}
	if ValidatePassword("12345678") != nil {
		t.Fatal("8-char password should be accepted")
	}
	hash, err := HashPassword("test-password")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "test-password") || VerifyPassword(hash, "wrong") || VerifyPassword("", "x") {
		t.Fatal("password verification mismatch")
	}
	token, key, err := NewSessionToken()
	if err != nil || token == "" || key == "" || HashSessionToken(token) != key {
		t.Fatalf("session token mismatch: %q %q %v", token, key, err)
	}
	if HashSessionToken(token+"x") == key {
		t.Fatal("token hash should be deterministic and distinct")
	}
}
