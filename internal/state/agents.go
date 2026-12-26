package state

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nats-io/nats.go"
)

// AgentRecord is a registered worker identity persisted in the
// <prefix>_agents KV bucket. The bucket has no TTL: identities must be
// explicitly disabled, rotated or deleted. Only the SHA-256 hash of the worker
// token is stored; plaintext token material is never persisted.
type AgentRecord struct {
	WorkerID  string `json:"worker_id"`
	Name      string `json:"name,omitempty"`
	TokenHash string `json:"token_hash"`
	Disabled  bool   `json:"disabled,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	RotatedAt string `json:"rotated_at,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
}

func agentKVKey(workerID string) string {
	return "a." + base64.RawURLEncoding.EncodeToString([]byte(workerID))
}

func workerIDFromAgentKV(key string) string {
	raw, ok := strings.CutPrefix(key, "a.")
	if !ok {
		return key
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return key
	}
	return string(b)
}

// ListAgents returns all registered agents sorted by worker id.
func (s *KVStore) ListAgents() ([]AgentRecord, error) {
	entries, err := s.allEntries(s.agents, false)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	out := make([]AgentRecord, 0, len(entries))
	for _, e := range entries {
		var rec AgentRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		if rec.WorkerID == "" {
			rec.WorkerID = workerIDFromAgentKV(e.Key())
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkerID < out[j].WorkerID })
	return out, nil
}

// GetAgent reads one registered agent by worker id.
func (s *KVStore) GetAgent(workerID string) (AgentRecord, bool, error) {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return AgentRecord{}, false, nil
	}
	entry, err := s.agents.Get(agentKVKey(workerID))
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return AgentRecord{}, false, nil
	}
	if err != nil {
		return AgentRecord{}, false, fmt.Errorf("get agent %s: %w", workerID, err)
	}
	var rec AgentRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return AgentRecord{}, false, fmt.Errorf("decode agent %s: %w", workerID, err)
	}
	rec.WorkerID = workerID
	return rec, true, nil
}

// PutAgent creates or replaces a registered agent record.
func (s *KVStore) PutAgent(rec AgentRecord) error {
	key := strings.TrimSpace(rec.WorkerID)
	if key == "" {
		return errors.New("agent worker_id is required")
	}
	if strings.TrimSpace(rec.TokenHash) == "" {
		return errors.New("agent token hash is required")
	}
	rec.WorkerID = key
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.agents.Put(agentKVKey(key), data); err != nil {
		return fmt.Errorf("put agent %s: %w", key, err)
	}
	return nil
}

// DeleteAgent removes a registered agent by worker id (idempotent).
func (s *KVStore) DeleteAgent(workerID string) error {
	key := strings.TrimSpace(workerID)
	if key == "" {
		return nil
	}
	if err := s.agents.Purge(agentKVKey(key)); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("delete agent %s: %w", key, err)
	}
	return nil
}

// GetAgentByTokenHash finds the agent whose stored token hash matches
// tokenHash. Disabled agents are still returned so callers can distinguish a
// disabled token (403) from an unknown token (401).
func (s *KVStore) GetAgentByTokenHash(tokenHash string) (AgentRecord, bool, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return AgentRecord{}, false, nil
	}
	entries, err := s.allEntries(s.agents, false)
	if err != nil {
		return AgentRecord{}, false, fmt.Errorf("lookup agent token: %w", err)
	}
	for _, e := range entries {
		var rec AgentRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(tokenHash)) == 1 {
			if rec.WorkerID == "" {
				rec.WorkerID = workerIDFromAgentKV(e.Key())
			}
			return rec, true, nil
		}
	}
	return AgentRecord{}, false, nil
}
