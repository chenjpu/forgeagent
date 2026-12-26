// Package auth provides console account roles, password hashing and session
// token helpers shared by the control plane.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Role is the console permission level stored on a user account.
type Role string

const (
	// RoleOwner manages users and every project/operation. There is always at
	// least one enabled owner.
	RoleOwner Role = "owner"
	// RoleAdmin manages projects, credentials, rules and webhooks plus all
	// operator actions. It cannot manage users or delete projects.
	RoleAdmin Role = "admin"
	// RoleOperator runs day-to-day operations: replay, DLQ, session reset,
	// worker forget and bot checks. It cannot change project configuration.
	RoleOperator Role = "operator"
	// RoleViewer can read all control-plane views but cannot mutate anything.
	RoleViewer Role = "viewer"
)

const (
	SessionTTL     = 7 * 24 * time.Hour
	MinPasswordLen = 8
	MaxPasswordLen = 1024
)

// ParseRole normalizes and validates a role string.
func ParseRole(raw string) (Role, bool) {
	switch Role(strings.ToLower(strings.TrimSpace(raw))) {
	case RoleOwner:
		return RoleOwner, true
	case RoleAdmin:
		return RoleAdmin, true
	case RoleOperator:
		return RoleOperator, true
	case RoleViewer:
		return RoleViewer, true
	default:
		return "", false
	}
}

// ValidRole reports whether raw is a known role.
func ValidRole(raw string) bool {
	_, ok := ParseRole(raw)
	return ok
}

func roleRank(r Role) int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// HasAtLeast reports whether actual has at least the permissions of required.
func HasAtLeast(actual Role, required Role) bool {
	return roleRank(actual) >= roleRank(required)
}

// NormalizeUsername canonicalizes a login name (trim + lower-case).
func NormalizeUsername(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// NormalizeDisplayName trims a display name.
func NormalizeDisplayName(raw string) string {
	return strings.TrimSpace(raw)
}

// ValidatePassword enforces the console password policy.
func ValidatePassword(password string) error {
	if len(password) < MinPasswordLen {
		return errors.New("password must be at least 8 characters")
	}
	if len(password) > MaxPasswordLen {
		return errors.New("password is too long")
	}
	return nil
}

// HashPassword hashes a password with bcrypt.
func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// VerifyPassword compares a plain password with a stored hash in constant time
// (bcrypt implementation).
func VerifyPassword(hash, password string) bool {
	if strings.TrimSpace(hash) == "" || password == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// NewSessionToken creates a random session token and its SHA-256 key.
func NewSessionToken() (token, key string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(buf)
	return token, HashSessionToken(token), nil
}

// HashSessionToken returns the KV key for a session token.
func HashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// BearerToken extracts a Bearer credential from an Authorization header value.
func BearerToken(header string) string {
	h := strings.TrimSpace(header)
	if len(h) <= 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

// Principal is the authenticated console user attached to a request context.
type Principal struct {
	Username    string
	DisplayName string
	Role        Role
	Method      string // "session" or "basic"
	SessionHash string // hashed session token for bearer logins
}

type principalKey struct{}

// WithPrincipal stores the authenticated principal in ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFromContext returns the principal attached by the auth middleware.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
