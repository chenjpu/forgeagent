package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// UserAccount is a console user persisted in the <prefix>_users KV bucket.
// PasswordHash is an argon2/bcrypt-style hash and is never returned by the
// control API.
type UserAccount struct {
	Username     string `json:"username"`
	DisplayName  string `json:"display_name,omitempty"`
	PasswordHash string `json:"password_hash"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	CreatedBy    string `json:"created_by,omitempty"`
}

// SessionRecord maps a hashed session token to a user and expiry timestamp.
type SessionRecord struct {
	Username  string `json:"username"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// ListUsers returns all accounts sorted by username.
func (s *KVStore) ListUsers() ([]UserAccount, error) {
	entries, err := s.allEntries(s.users, false)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := make([]UserAccount, 0, len(entries))
	for _, e := range entries {
		var u UserAccount
		if err := json.Unmarshal(e.Value(), &u); err != nil {
			continue
		}
		if u.Username == "" {
			u.Username = e.Key()
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

// GetUser reads one account by normalized username.
func (s *KVStore) GetUser(username string) (UserAccount, bool, error) {
	key := strings.TrimSpace(username)
	if key == "" {
		return UserAccount{}, false, nil
	}
	entry, err := s.users.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return UserAccount{}, false, nil
	}
	if err != nil {
		return UserAccount{}, false, fmt.Errorf("get user %s: %w", key, err)
	}
	var u UserAccount
	if err := json.Unmarshal(entry.Value(), &u); err != nil {
		return UserAccount{}, false, fmt.Errorf("decode user %s: %w", key, err)
	}
	u.Username = key
	return u, true, nil
}

// PutUser creates or replaces an account.
func (s *KVStore) PutUser(u UserAccount) error {
	key := strings.TrimSpace(u.Username)
	if key == "" {
		return errors.New("user username is required")
	}
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	if _, err := s.users.Put(key, data); err != nil {
		return fmt.Errorf("put user %s: %w", key, err)
	}
	return nil
}

// DeleteUser removes an account by username (idempotent).
func (s *KVStore) DeleteUser(username string) error {
	key := strings.TrimSpace(username)
	if key == "" {
		return nil
	}
	if err := s.users.Purge(key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("delete user %s: %w", key, err)
	}
	return nil
}

// PutSession stores a hashed login session token.
func (s *KVStore) PutSession(tokenHash string, rec SessionRecord) error {
	if strings.TrimSpace(tokenHash) == "" {
		return errors.New("session token hash is required")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.sessions.Put(tokenHash, data); err != nil {
		return fmt.Errorf("put session: %w", err)
	}
	return nil
}

// GetSession reads a session by hashed token.
func (s *KVStore) GetSession(tokenHash string) (SessionRecord, bool, error) {
	if strings.TrimSpace(tokenHash) == "" {
		return SessionRecord{}, false, nil
	}
	entry, err := s.sessions.Get(tokenHash)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return SessionRecord{}, false, nil
	}
	if err != nil {
		return SessionRecord{}, false, fmt.Errorf("get session: %w", err)
	}
	var rec SessionRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return SessionRecord{}, false, fmt.Errorf("decode session: %w", err)
	}
	if rec.ExpiresAt != "" {
		if at, err := time.Parse(time.RFC3339, rec.ExpiresAt); err != nil || !at.After(s.now()) {
			_ = s.DeleteSession(tokenHash)
			return SessionRecord{}, false, nil
		}
	}
	return rec, true, nil
}

// DeleteSession removes a session token hash (idempotent).
func (s *KVStore) DeleteSession(tokenHash string) error {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return nil
	}
	if err := s.sessions.Purge(tokenHash); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// ListSessions returns all session records keyed by token hash. It is used
// for one-time migration from KV to the relational control-plane store.
func (s *KVStore) ListSessions() (map[string]SessionRecord, error) {
	entries, err := s.allEntries(s.sessions, false)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	out := make(map[string]SessionRecord, len(entries))
	for _, e := range entries {
		var rec SessionRecord
		if json.Unmarshal(e.Value(), &rec) == nil {
			out[e.Key()] = rec
		}
	}
	return out, nil
}

// DeleteUserSessions removes all sessions belonging to username.
func (s *KVStore) DeleteUserSessions(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	entries, err := s.allEntries(s.sessions, false)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}
	for _, e := range entries {
		var rec SessionRecord
		if json.Unmarshal(e.Value(), &rec) == nil && rec.Username == username {
			_ = s.DeleteSession(e.Key())
		}
	}
	return nil
}
