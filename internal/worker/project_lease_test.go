package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/scheduler"
	"github.com/chenjpu/forgeagent/internal/state"
)

type stubProjectLeaseStore struct {
	mu            sync.Mutex
	now           func() time.Time
	leases        map[string]state.ProjectLeaseRecord
	acquireCalls  int
	renewCalls    int
	releaseCalls  int
	renewErr      error
	renewFailures int
}

func newStubProjectLeaseStore() *stubProjectLeaseStore {
	return &stubProjectLeaseStore{
		now:    func() time.Time { return time.Now().UTC() },
		leases: make(map[string]state.ProjectLeaseRecord),
	}
}

func (m *stubProjectLeaseStore) block(rec state.ProjectLeaseRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leases[rec.ProjectID] = rec
}

func (m *stubProjectLeaseStore) clear(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.leases, projectID)
}

func (m *stubProjectLeaseStore) expire(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.leases[projectID]
	if !ok {
		return
	}
	rec.ExpiresAt = m.now().Add(-time.Millisecond).UnixMilli()
	m.leases[projectID] = rec
}

func (m *stubProjectLeaseStore) failRenew(err error, times int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renewErr = err
	if times <= 0 {
		m.renewFailures = -1
	} else {
		m.renewFailures = times
	}
}

func (m *stubProjectLeaseStore) snapshot(projectID string) (state.ProjectLeaseRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.leases[projectID]
	return rec, ok
}

func (m *stubProjectLeaseStore) AcquireProjectLease(projectID, workerID, instanceID, hostname string, ttl time.Duration) (state.ProjectLeaseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acquireCalls++
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	now := m.now()
	existing, ok := m.leases[projectID]
	if ok && existing.ExpiresAt > now.UnixMilli() && (existing.WorkerID != workerID || existing.InstanceID != instanceID) {
		return state.ProjectLeaseRecord{}, &state.ProjectLeaseHeldError{
			ProjectID: projectID, WorkerID: existing.WorkerID, InstanceID: existing.InstanceID,
			Hostname: existing.Hostname, Epoch: existing.Epoch, ExpiresAt: time.UnixMilli(existing.ExpiresAt),
		}
	}
	epoch := existing.Epoch
	if !ok || existing.WorkerID != workerID || existing.InstanceID != instanceID || existing.ExpiresAt <= now.UnixMilli() {
		epoch++
	}
	if epoch == 0 {
		epoch = 1
	}
	rec := state.ProjectLeaseRecord{
		ProjectID: projectID, WorkerID: workerID, InstanceID: instanceID,
		Hostname: hostname, Epoch: epoch, ExpiresAt: now.Add(ttl).UnixMilli(),
	}
	m.leases[projectID] = rec
	return rec, nil
}

func (m *stubProjectLeaseStore) RenewProjectLease(projectID, workerID, instanceID string, ttl time.Duration) (state.ProjectLeaseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renewCalls++
	if m.renewErr != nil && m.renewFailures != 0 {
		err := m.renewErr
		if m.renewFailures > 0 {
			m.renewFailures--
			if m.renewFailures == 0 {
				m.renewErr = nil
			}
		}
		return state.ProjectLeaseRecord{}, err
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	rec, ok := m.leases[projectID]
	if !ok || rec.WorkerID != workerID || rec.InstanceID != instanceID {
		return state.ProjectLeaseRecord{}, state.ErrProjectLeaseLost
	}
	rec.ExpiresAt = m.now().Add(ttl).UnixMilli()
	m.leases[projectID] = rec
	return rec, nil
}

func (m *stubProjectLeaseStore) ReleaseProjectLease(projectID, workerID, instanceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseCalls++
	rec, ok := m.leases[projectID]
	if !ok {
		return nil
	}
	if rec.WorkerID != workerID || rec.InstanceID != instanceID {
		return state.ErrProjectLeaseLost
	}
	delete(m.leases, projectID)
	return nil
}

func (m *stubProjectLeaseStore) GetProjectLease(projectID string) (state.ProjectLeaseRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.leases[projectID]
	return rec, ok, nil
}

func (m *stubProjectLeaseStore) ForceReleaseProjectLease(projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.leases, projectID)
	return nil
}

func TestSupervisorPrimaryStandbyLeasePolicy(t *testing.T) {
	t.Run("explicit standby list excludes unlisted worker", func(t *testing.T) {
		f := newFixture(t)
		logs := &logBuffer{}
		f.sup.logf = logs.logf
		f.sup.mu.Lock()
		f.sup.projects["demo"].PrimaryWorker = "worker-primary"
		f.sup.projects["demo"].StandbyWorkers = []string{"worker-3"}
		f.sup.mu.Unlock()
		lease := newStubProjectLeaseStore()
		f.sup.SetProjectLeaseStore(lease, "inst-1")
		f.sup.syncProjectLeases(context.Background())
		if f.sup.projectOwned("demo") {
			t.Fatal("worker excluded by primary/standby routing must not acquire lease")
		}
		if !strings.Contains(logs.String(), "project routing excludes this worker project=demo") ||
			!strings.Contains(logs.String(), "primary_worker=worker-primary") {
			t.Fatalf("missing routing exclusion log: %s", logs.String())
		}
	})

	t.Run("configured standby waits primary grace before takeover", func(t *testing.T) {
		f := newFixture(t)
		logs := &logBuffer{}
		f.sup.logf = logs.logf
		f.sup.mu.Lock()
		f.sup.projects["demo"].PrimaryWorker = "worker-primary"
		f.sup.projects["demo"].StandbyWorkers = []string{"worker-1"}
		f.sup.mu.Unlock()
		lease := newStubProjectLeaseStore()
		f.sup.SetProjectLeaseStore(lease, "inst-1")
		f.sup.primaryFailoverGrace = 80 * time.Millisecond
		f.sup.syncProjectLeases(context.Background())
		if f.sup.projectOwned("demo") {
			t.Fatal("standby must wait primary grace before taking an absent lease")
		}
		if !strings.Contains(logs.String(), "waiting_for_primary_worker=worker-primary") {
			t.Fatalf("missing standby grace log: %s", logs.String())
		}
		time.Sleep(100 * time.Millisecond)
		f.sup.syncProjectLeases(context.Background())
		if !f.sup.projectOwned("demo") {
			t.Fatal("standby should acquire after primary grace and absent/expired lease")
		}
	})

	t.Run("primary acquires without grace but never preempts live lease", func(t *testing.T) {
		f := newFixture(t)
		f.sup.cfg.WorkerID = "worker-primary"
		f.sup.mu.Lock()
		f.sup.projects["demo"].PrimaryWorker = "worker-primary"
		f.sup.projects["demo"].StandbyWorkers = []string{"worker-1"}
		f.sup.mu.Unlock()
		lease := newStubProjectLeaseStore()
		f.sup.SetProjectLeaseStore(lease, "inst-primary")
		f.sup.primaryFailoverGrace = time.Hour
		f.sup.syncProjectLeases(context.Background())
		if !f.sup.projectOwned("demo") {
			t.Fatal("primary must acquire a free lease immediately")
		}

		// Another primary worker instance sees the live lease held by a standby
		// and must not preempt it.
		lease.block(state.ProjectLeaseRecord{
			ProjectID: "demo", WorkerID: "worker-1", InstanceID: "inst-standby",
			Epoch: 4, ExpiresAt: lease.now().Add(time.Minute).UnixMilli(),
		})
		g := newFixture(t)
		g.sup.cfg.WorkerID = "worker-primary"
		g.sup.mu.Lock()
		g.sup.projects["demo"].PrimaryWorker = "worker-primary"
		g.sup.mu.Unlock()
		g.sup.SetProjectLeaseStore(lease, "inst-primary-2")
		g.sup.syncProjectLeases(context.Background())
		if g.sup.projectOwned("demo") {
			t.Fatal("primary must not preempt a live standby lease")
		}
	})

	t.Run("force release lets primary reclaim before standby grace", func(t *testing.T) {
		lease := newStubProjectLeaseStore()
		lease.block(state.ProjectLeaseRecord{
			ProjectID: "demo", WorkerID: "worker-standby", InstanceID: "inst-s",
			Epoch: 2, ExpiresAt: lease.now().Add(time.Minute).UnixMilli(),
		})
		primary := newFixture(t)
		primary.sup.cfg.WorkerID = "worker-primary"
		primary.sup.mu.Lock()
		primary.sup.projects["demo"].PrimaryWorker = "worker-primary"
		primary.sup.projects["demo"].StandbyWorkers = []string{"worker-standby"}
		primary.sup.mu.Unlock()
		primary.sup.SetProjectLeaseStore(lease, "inst-primary")
		primary.sup.primaryFailoverGrace = time.Hour
		primary.sup.syncProjectLeases(context.Background())
		if primary.sup.projectOwned("demo") {
			t.Fatal("primary should stay standby while another live lease exists")
		}
		if err := lease.ForceReleaseProjectLease("demo"); err != nil {
			t.Fatal(err)
		}
		primary.sup.syncProjectLeases(context.Background())
		if !primary.sup.projectOwned("demo") {
			t.Fatal("primary should reclaim force-released lease without grace")
		}
	})
}

func TestSupervisorProjectLeaseOwnershipSessionAndReconcile(t *testing.T) {
	f := newFixture(t)
	logs := &logBuffer{}
	f.sup.logf = logs.logf
	lease := newStubProjectLeaseStore()
	lease.block(state.ProjectLeaseRecord{
		ProjectID: "demo", WorkerID: "worker-2", InstanceID: "inst-2", Hostname: "host-2",
		Epoch: 7, ExpiresAt: lease.now().Add(time.Minute).UnixMilli(),
	})
	f.sup.SetProjectLeaseStore(lease, "inst-1")
	ctx := context.Background()

	// Standby: no project ownership, event handling fails closed, reconcile skips.
	f.sup.syncProjectLeases(ctx)
	if f.sup.projectOwned("demo") {
		t.Fatal("standby must not own the project")
	}
	if got := f.sup.activeProjectIDs(); len(got) != 0 {
		t.Fatalf("active projects = %v, want empty for standby", got)
	}
	if !strings.Contains(logs.String(), "project lease standby project=demo") ||
		!strings.Contains(logs.String(), "owner_worker=worker-2") {
		t.Fatalf("missing standby log: %s", logs.String())
	}
	f.g.seedIssue(7, gitea.Issue{Title: "Owned task", Body: "Body", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent please help")
	if err := f.sup.handle(ctx, issueCommentEvent("d-1", 7)); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("standby handle error = %v, want not owned", err)
	}
	if f.o.sessionCount() != 0 || f.processed("demo:d-1") {
		t.Fatalf("standby must not process: sessions=%d processed=%v", f.o.sessionCount(), f.processed("demo:d-1"))
	}
	if err := f.store.PutResource("gitea/demo/issue/7", state.ResourceState{
		SessionID: "ses_existing", LastCommentID: 0,
	}); err != nil {
		t.Fatal(err)
	}
	f.sup.reconcileOnce(ctx)
	f.sup.statsMu.Lock()
	checked := f.sup.reconcile.checked
	f.sup.statsMu.Unlock()
	if checked != 0 {
		t.Fatalf("standby reconcile checked=%d, want 0", checked)
	}

	// After the old owner's lease expires, standby takes over.
	lease.expire("demo")
	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") || len(f.sup.activeProjectIDs()) != 1 {
		t.Fatalf("takeover ownership=%v active=%v", f.sup.projectOwned("demo"), f.sup.activeProjectIDs())
	}
	if rec, ok := lease.snapshot("demo"); !ok || rec.WorkerID != "worker-1" || rec.InstanceID != "inst-1" || rec.Epoch != 8 {
		t.Fatalf("lease after takeover = %+v ok=%v", rec, ok)
	}
	if !strings.Contains(logs.String(), "project lease acquired project=demo worker_id=worker-1 instance_id=inst-1") {
		t.Fatalf("missing acquire log: %s", logs.String())
	}
	if err := f.sup.handle(ctx, issueCommentEvent("d-1", 7)); err != nil {
		t.Fatalf("owner handle d-1: %v", err)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("owner sessions = %d, want 1", f.o.sessionCount())
	}
	rec, _ := f.resource("gitea/demo/issue/7")
	if rec.SessionID != "ses_1" || rec.SessionWorkerID != "worker-1" || rec.SessionInstanceID != f.sup.sessionOwnerInstance {
		t.Fatalf("resource after owner handle = %+v", rec)
	}

	// A session owned by another worker/OpenCode instance is not reused.
	rec.SessionWorkerID = "worker-old"
	rec.SessionInstanceID = "oc-old"
	if err := f.store.PutResource("gitea/demo/issue/7", rec); err != nil {
		t.Fatal(err)
	}
	f.g.addHumanComment(7, "bob", "@agent follow up")
	if err := f.sup.handle(ctx, issueCommentEvent("d-2", 7)); err != nil {
		t.Fatalf("handle d-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions after owner mismatch = %d, want 2 (recreated)", f.o.sessionCount())
	}
	rebuilt := f.o.prompts("ses_2")
	if len(rebuilt) != 1 || !strings.Contains(rebuilt[0], "Current description:") {
		t.Fatalf("recreated session prompt should be fresh with full context: %v", rebuilt)
	}
	if !strings.Contains(logs.String(), "session owner changed key=gitea/demo/issue/7") {
		t.Fatalf("missing session owner rebuild log: %s", logs.String())
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.SessionID != "ses_2" || rec.SessionWorkerID != "worker-1" || rec.SessionInstanceID != f.sup.sessionOwnerInstance {
		t.Fatalf("resource after rebuild = %+v", rec)
	}

	f.sup.releaseProjectLeases()
	if f.sup.projectOwned("demo") {
		t.Fatal("project ownership should be released")
	}
	if _, ok := lease.snapshot("demo"); ok {
		t.Fatal("project lease should be removed after release")
	}
}

func TestSupervisorProjectLeaseRecoversPendingOnlyWhenOwned(t *testing.T) {
	f := newFixture(t)
	lease := newStubProjectLeaseStore()
	lease.block(state.ProjectLeaseRecord{
		ProjectID: "demo", WorkerID: "worker-2", InstanceID: "inst-2",
		Epoch: 1, ExpiresAt: lease.now().Add(time.Minute).UnixMilli(),
	})
	f.sup.SetProjectLeaseStore(lease, "inst-1")
	if _, err := f.store.AddPending(issueCommentEvent("pending-1", 7)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 2)
	f.sup.sched = scheduler.NewScheduler(ctx, func(_ context.Context, b event.Event) error {
		got <- b.Delivery
		return nil
	}, nil, 1, time.Millisecond)

	// Standby must not recover pending events.
	f.sup.recoverPendingOwned()
	f.sup.syncProjectLeases(ctx)
	select {
	case d := <-got:
		t.Fatalf("standby recovered pending delivery %s", d)
	case <-time.After(80 * time.Millisecond):
	}
	// Once ownership is acquired, pending events for the project are recovered.
	lease.expire("demo")
	f.sup.syncProjectLeases(ctx)
	select {
	case d := <-got:
		if d != "pending-1" {
			t.Fatalf("recovered delivery = %q, want pending-1", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pending recovery after project lease acquire")
	}
}

func TestWorkerStandbyDoesNotSubscribeUntilLeaseAvailable(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	prefix += "pl"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	cfg := workerJSConfig(t, prefix, ts.URL)
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	lease := newStubProjectLeaseStore()
	lease.block(state.ProjectLeaseRecord{
		ProjectID: "demo", WorkerID: "other-worker", InstanceID: "inst-other",
		Epoch: 1, ExpiresAt: lease.now().Add(time.Hour).UnixMilli(),
	})
	logs := &workerTSLog{}
	sup, err := NewSupervisor(cfg, kv, opencode.NewClient(cfg.OpenCode.URL, cfg.OpenCode.Password, ""), logs.Printf)
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	sup.SetNATSConn(nc)
	sup.SetProjectLeaseStore(lease, "inst-test")
	sup.projectLeaseInterval = 30 * time.Millisecond
	sup.projectLeaseTTL = 300 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("worker Run did not stop after cancel")
		}
	}()

	stream := eventstream.StreamName(prefix)
	consumer := eventstream.ConsumerName(prefix, "demo", event.DomainIssue)
	waitWorker(t, 5*time.Second, "event stream", func() bool {
		_, err := js.StreamInfo(stream)
		return err == nil
	})
	waitWorker(t, 5*time.Second, "standby log", func() bool {
		return strings.Contains(logs.String(), "project lease standby project=demo")
	})
	if _, err := js.ConsumerInfo(stream, consumer); err == nil {
		t.Fatal("standby worker must not bind/create the project consumer")
	}

	lease.expire("demo")
	waitWorker(t, 5*time.Second, "consumer after lease acquisition", func() bool {
		_, err := js.ConsumerInfo(stream, consumer)
		return err == nil
	})
	waitWorker(t, 5*time.Second, "acquire/subscribe logs", func() bool {
		return strings.Contains(logs.String(), "project lease acquired project=demo worker_id="+cfg.WorkerID) &&
			strings.Contains(logs.String(), "subscribed stream="+stream+" consumer="+consumer)
	})
}

func TestSupervisorProjectLeaseRetriesTransientRenewFailure(t *testing.T) {
	f := newFixture(t)
	logs := &logBuffer{}
	f.sup.logf = logs.logf
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	lease := newStubProjectLeaseStore()
	lease.now = func() time.Time { return now }
	f.sup.now = func() time.Time { return now }
	f.sup.SetProjectLeaseStore(lease, "inst-1")
	f.sup.projectLeaseTTL = 60 * time.Second
	ctx := context.Background()

	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("worker should acquire a free project lease")
	}
	lease.failRenew(errors.New("get project lease demo: context deadline exceeded"), 1)

	now = now.Add(5 * time.Second)
	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("transient renew timeout must keep project ownership while the lease is still valid")
	}
	if !strings.Contains(logs.String(), "project lease renew failed project=demo") ||
		!strings.Contains(logs.String(), "retrying") {
		t.Fatalf("missing transient renew retry log: %s", logs.String())
	}

	// The next lease loop tick retries and recovers.
	now = now.Add(5 * time.Second)
	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("project ownership should remain after a successful retry")
	}
	lease.mu.Lock()
	calls := lease.renewCalls
	lease.mu.Unlock()
	if calls < 2 {
		t.Fatalf("renew calls = %d, want failed attempt plus successful retry", calls)
	}
}

func TestSupervisorProjectLeaseStopsWhenRenewalNeverRecovers(t *testing.T) {
	f := newFixture(t)
	logs := &logBuffer{}
	f.sup.logf = logs.logf
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	lease := newStubProjectLeaseStore()
	lease.now = func() time.Time { return now }
	f.sup.now = func() time.Time { return now }
	f.sup.SetProjectLeaseStore(lease, "inst-1")
	f.sup.projectLeaseTTL = 60 * time.Second
	ctx := context.Background()

	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("worker should acquire a free project lease")
	}
	lease.failRenew(errors.New("get project lease demo: context deadline exceeded"), 0)

	now = now.Add(50 * time.Second)
	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("project ownership should survive while lease has more than the safety margin left")
	}

	now = now.Add(5 * time.Second)
	f.sup.syncProjectLeases(ctx)
	if f.sup.projectOwned("demo") {
		t.Fatal("project ownership must be dropped before the unrenewed lease expires")
	}
	if !strings.Contains(logs.String(), "lease expired, leaving active role") {
		t.Fatalf("missing lease expiry log: %s", logs.String())
	}
}

func TestSupervisorProjectLeaseLeavesImmediatelyOnOwnershipLoss(t *testing.T) {
	f := newFixture(t)
	logs := &logBuffer{}
	f.sup.logf = logs.logf
	lease := newStubProjectLeaseStore()
	f.sup.SetProjectLeaseStore(lease, "inst-1")
	ctx := context.Background()

	f.sup.syncProjectLeases(ctx)
	if !f.sup.projectOwned("demo") {
		t.Fatal("worker should acquire a free project lease")
	}
	lease.clear("demo")
	f.sup.syncProjectLeases(ctx)
	if f.sup.projectOwned("demo") {
		t.Fatal("worker must leave active role immediately when the project lease is lost")
	}
	if !strings.Contains(logs.String(), "project lease lost project=demo") {
		t.Fatalf("missing project lease loss log: %s", logs.String())
	}
}
