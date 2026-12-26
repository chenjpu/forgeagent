package database

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

func TestStoreProjectGuardsSQLite(t *testing.T) {
	st := openTestSQLite(t)
	exerciseProjectGuardSemantics(t, st, "sqlite")
	exerciseProjectGuardConcurrency(t, st, "sqlite-conc")
}

func TestStoreProjectGuardsPostgresOptional(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FORGEAGENT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FORGEAGENT_TEST_POSTGRES_DSN to run the PostgreSQL integration test")
	}
	st, err := Open(context.Background(), Config{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("Open postgres: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	exerciseProjectGuardSemantics(t, st, "pg-"+suffix)
	exerciseProjectGuardConcurrency(t, st, "pg-conc-"+suffix)
}

func exerciseProjectGuardSemantics(t *testing.T, st *Store, prefix string) {
	t.Helper()
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	demo := prefix + "-demo"
	cb := prefix + "-cb"
	prune := prefix + "-prune"
	policy := state.ProjectGuardPolicy{
		MaxConcurrent: 1, MinTriggerInterval: 30 * time.Second,
		MaxPerMinute: 2, MaxPerDay: 3, MaxFailures: 2, Cooldown: time.Minute,
	}

	slot1, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/1", "d-1", policy, t0, time.Minute)
	if err != nil || !allowed || slot1 == "" {
		t.Fatalf("first admit slot=%q allowed=%v reason=%q err=%v", slot1, allowed, reason, err)
	}
	// Retry of the same delivery is allowed to reach the concurrency check but
	// still respects the held slot.
	if _, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/1", "d-1", policy, t0.Add(time.Second), time.Minute); err != nil || allowed || reason != "project_concurrency" {
		t.Fatalf("retry while slot held allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if err := st.ReleaseProjectGuard(demo, slot1); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Retry does not consume minute/day budget again.
	slot1b, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/1", "d-1", policy, t0.Add(2*time.Second), time.Minute)
	if err != nil || !allowed {
		t.Fatalf("retry after release slot=%q allowed=%v reason=%q err=%v", slot1b, allowed, reason, err)
	}
	if err := st.ReleaseProjectGuard(demo, slot1b); err != nil {
		t.Fatal(err)
	}
	// A new resource inside the debounce window is denied.
	if _, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/1", "d-2", policy, t0.Add(29*time.Second), time.Minute); err != nil || allowed || reason != "resource_interval" {
		t.Fatalf("debounce allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// Another resource consumes the second per-minute slot.
	slot2, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/2", "d-3", policy, t0.Add(3*time.Second), time.Minute)
	if err != nil || !allowed {
		t.Fatalf("second resource slot=%q allowed=%v reason=%q err=%v", slot2, allowed, reason, err)
	}
	if err := st.ReleaseProjectGuard(demo, slot2); err != nil {
		t.Fatal(err)
	}
	// Third trigger in the same minute is denied by the shared budget.
	if _, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/3", "d-4", policy, t0.Add(4*time.Second), time.Minute); err != nil || allowed || reason != "minute_limit" {
		t.Fatalf("minute limit allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// Next minute consumes the last daily trigger.
	slot3, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/2", "d-5", policy, t0.Add(61*time.Second), time.Minute)
	if err != nil || !allowed {
		t.Fatalf("third day slot=%q allowed=%v reason=%q err=%v", slot3, allowed, reason, err)
	}
	if err := st.ReleaseProjectGuard(demo, slot3); err != nil {
		t.Fatal(err)
	}
	// Fourth trigger of the day is denied.
	if _, allowed, reason, err := st.AdmitProjectGuard(demo, "gitea/demo/issue/4", "d-6", policy, t0.Add(62*time.Second), time.Minute); err != nil || allowed || reason != "day_limit" {
		t.Fatalf("day limit allowed=%v reason=%q err=%v", allowed, reason, err)
	}

	// Circuit breaker: failures trip after the threshold, reject even retries
	// and expire after cooldown; success resets the failure count.
	cbPolicy := state.ProjectGuardPolicy{MaxFailures: 2, Cooldown: time.Minute}
	if tripped, err := st.RecordProjectGuardFailure(cb, t0, 2, time.Minute); err != nil || tripped {
		t.Fatalf("first failure tripped=%v err=%v", tripped, err)
	}
	if tripped, err := st.RecordProjectGuardFailure(cb, t0.Add(time.Second), 2, time.Minute); err != nil || !tripped {
		t.Fatalf("second failure tripped=%v err=%v", tripped, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(cb, "gitea/cb/issue/1", "cb-1", cbPolicy, t0.Add(30*time.Second), time.Minute); err != nil || allowed || reason != "circuit_open" {
		t.Fatalf("circuit open allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(prefix+"-other", "gitea/other/issue/1", "other-1", cbPolicy, t0.Add(30*time.Second), time.Minute); err != nil || !allowed {
		t.Fatalf("other project allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(cb, "gitea/cb/issue/1", "cb-2", cbPolicy, t0.Add(62*time.Second), time.Minute); err != nil || !allowed {
		t.Fatalf("after cooldown allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if err := st.RecordProjectGuardSuccess(cb); err != nil {
		t.Fatalf("success: %v", err)
	}
	if tripped, err := st.RecordProjectGuardFailure(cb, t0.Add(time.Minute), 2, time.Minute); err != nil || tripped {
		t.Fatalf("failure after success tripped=%v err=%v", tripped, err)
	}
	if tripped, err := st.RecordProjectGuardFailure(cb, t0.Add(time.Minute), 2, time.Minute); err != nil || !tripped {
		t.Fatalf("second failure after success tripped=%v err=%v", tripped, err)
	}

	// Expired concurrency slots are pruned on the next admission.
	prunePolicy := state.ProjectGuardPolicy{MaxConcurrent: 1}
	slotP, allowed, reason, err := st.AdmitProjectGuard(prune, "gitea/p/issue/1", "p-1", prunePolicy, t0, time.Minute)
	if err != nil || !allowed || slotP == "" {
		t.Fatalf("prune admit slot=%q allowed=%v reason=%q err=%v", slotP, allowed, reason, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(prune, "gitea/p/issue/2", "p-2", prunePolicy, t0.Add(30*time.Second), time.Minute); err != nil || allowed || reason != "project_concurrency" {
		t.Fatalf("prune held allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(prune, "gitea/p/issue/2", "p-3", prunePolicy, t0.Add(61*time.Second), time.Minute); err != nil || !allowed {
		t.Fatalf("prune expired allowed=%v reason=%q err=%v", allowed, reason, err)
	}

	// Delivery retry exemption expires after one hour and counts as new again.
	expiry := prefix + "-expiry"
	expiryPolicy := state.ProjectGuardPolicy{MaxPerDay: 1}
	if _, allowed, reason, err := st.AdmitProjectGuard(expiry, "gitea/e/issue/1", "e-1", expiryPolicy, t0, time.Minute); err != nil || !allowed {
		t.Fatalf("expiry first allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(expiry, "gitea/e/issue/1", "e-1", expiryPolicy, t0.Add(2*time.Hour), time.Minute); err != nil || allowed || reason != "day_limit" {
		t.Fatalf("expiry after marker prune allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// Purge removes all guard state for a project.
	if err := st.DeleteProjectGuard(expiry); err != nil {
		t.Fatalf("DeleteProjectGuard: %v", err)
	}
	if _, allowed, reason, err := st.AdmitProjectGuard(expiry, "gitea/e/issue/1", "e-2", expiryPolicy, t0.Add(2*time.Hour), time.Minute); err != nil || !allowed {
		t.Fatalf("after DeleteProjectGuard allowed=%v reason=%q err=%v", allowed, reason, err)
	}
}

func exerciseProjectGuardConcurrency(t *testing.T, st *Store, project string) {
	t.Helper()
	policy := state.ProjectGuardPolicy{MaxPerDay: 5}
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	const callers = 20
	var allowed atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, ok, _, err := st.AdmitProjectGuard(
				project,
				fmt.Sprintf("gitea/%s/issue/%d", project, i),
				fmt.Sprintf("conc-%d", i),
				policy,
				now,
				time.Minute,
			)
			if err != nil {
				errs <- err
				return
			}
			if ok {
				allowed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent admit: %v", err)
	}
	if got := allowed.Load(); got != 5 {
		t.Fatalf("concurrent admissions allowed=%d, want exactly 5", got)
	}
}
