package state

import (
	"testing"
	"time"
)

func TestUsersSessionsLifecycleAndBucketTTLs(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix, SessionTTL: 2 * time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		bucket string
		ttl    time.Duration
	}{
		{prefix + "_users", 0},
		{prefix + "_sessions", 2 * time.Hour},
	} {
		st, err := js.KeyValue(tc.bucket)
		if err != nil {
			t.Fatalf("bucket %s missing: %v", tc.bucket, err)
		}
		status, err := st.Status()
		if err != nil {
			t.Fatalf("bucket %s status: %v", tc.bucket, err)
		}
		if got := status.TTL(); got != tc.ttl {
			t.Fatalf("bucket %s TTL = %s, want %s", tc.bucket, got, tc.ttl)
		}
	}

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	kv.now = func() time.Time { return now }
	if err := kv.PutUser(UserAccount{Username: "bob", DisplayName: "Bob", PasswordHash: "h", Role: "operator"}); err != nil {
		t.Fatal(err)
	}
	if err := kv.PutUser(UserAccount{Username: "alice", DisplayName: "Alice", PasswordHash: "h", Role: "owner"}); err != nil {
		t.Fatal(err)
	}
	users, err := kv.ListUsers()
	if err != nil || len(users) != 2 || users[0].Username != "alice" || users[1].Username != "bob" {
		t.Fatalf("ListUsers = %+v err=%v", users, err)
	}
	if u, ok, err := kv.GetUser(" bob "); err != nil || !ok || u.DisplayName != "Bob" {
		t.Fatalf("GetUser bob = %+v %v %v", u, ok, err)
	}
	if _, ok, err := kv.GetUser("missing"); err != nil || ok {
		t.Fatalf("GetUser missing = %v %v", ok, err)
	}

	expires := now.Add(time.Hour).Format(time.RFC3339)
	if err := kv.PutSession("hash1", SessionRecord{Username: "bob", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	if err := kv.PutSession("hash2", SessionRecord{Username: "alice", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := kv.GetSession("hash1"); err != nil || !ok || rec.Username != "bob" {
		t.Fatalf("GetSession valid = %+v %v %v", rec, ok, err)
	}
	if err := kv.DeleteUserSessions("bob"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := kv.GetSession("hash1"); ok {
		t.Fatal("bob session not revoked")
	}
	if _, ok, _ := kv.GetSession("hash2"); !ok {
		t.Fatal("alice session should remain")
	}
	kv.now = func() time.Time { return now.Add(2 * time.Hour) }
	if _, ok, _ := kv.GetSession("hash2"); ok {
		t.Fatal("expired session must be rejected")
	}
	if err := kv.DeleteSession("hash2"); err != nil {
		t.Fatal(err)
	}
	if err := kv.DeleteUser("bob"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := kv.GetUser("bob"); ok {
		t.Fatal("user still present after delete")
	}
}
