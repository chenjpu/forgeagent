package database

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestStoreSavePlatformConfigAtomicSQLite(t *testing.T) {
	st := openTestSQLite(t)
	exerciseSavePlatformConfigAtomic(t, st)
}

func TestStoreSavePlatformConfigAtomicPostgresOptional(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FORGEAGENT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FORGEAGENT_TEST_POSTGRES_DSN to run the PostgreSQL integration test")
	}
	st, err := Open(context.Background(), Config{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("Open postgres: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	exerciseSavePlatformConfigAtomic(t, st)
}

func exerciseSavePlatformConfigAtomic(t *testing.T, st *Store) {
	t.Helper()
	doc := settings.Document{
		Projects: []settings.Project{{ID: "demo", Name: "Demo", GiteaURL: "https://git.example", Repo: "o/r", Token: "secret-token"}},
		Workers:  map[string]settings.WorkerSettings{"0001": {Projects: []string{"demo"}, Role: "viewer"}},
	}
	saved, err := st.SavePlatformConfig(doc)
	if err != nil || saved.Revision <= 0 || saved.UpdatedAt == "" {
		t.Fatalf("SavePlatformConfig = %+v err=%v", saved, err)
	}
	latest, found, err := st.LatestPlatformConfig()
	if err != nil || !found || latest.Revision != saved.Revision || latest.Projects[0].Name != "Demo" {
		t.Fatalf("LatestPlatformConfig = %+v found=%v err=%v", latest, found, err)
	}
	snapshot, found, err := st.PlatformSnapshotByRevision(saved.Revision)
	if err != nil || !found || snapshot.Revision != saved.Revision || snapshot.Projects[0].Token != "secret-token" {
		t.Fatalf("PlatformSnapshotByRevision = %+v found=%v err=%v", snapshot, found, err)
	}
	desired, found, err := st.PlatformProjectionDesired()
	if err != nil || !found || desired != saved.Revision {
		t.Fatalf("PlatformProjectionDesired = %d found=%v err=%v", desired, found, err)
	}
	projects, err := st.ListProjectConfigs()
	if err != nil || len(projects) != 1 || projects[0].Revision != saved.Revision || !projects[0].TokenSet {
		t.Fatalf("ListProjectConfigs = %+v err=%v", projects, err)
	}
	agents, err := st.ListAgentConfigs()
	if err != nil || len(agents) != 1 || agents[0].Revision != saved.Revision {
		t.Fatalf("ListAgentConfigs = %+v err=%v", agents, err)
	}
	// Second save allocates the next DB revision and moves the cursor in the
	// same transaction.
	doc.Projects[0].Name = "Renamed"
	saved2, err := st.SavePlatformConfig(doc)
	if err != nil || saved2.Revision != saved.Revision+1 {
		t.Fatalf("second SavePlatformConfig = %+v err=%v", saved2, err)
	}
	if desired, _, _ := st.PlatformProjectionDesired(); desired != saved2.Revision {
		t.Fatalf("desired after second save = %d, want %d", desired, saved2.Revision)
	}
	if projects, _ := st.ListProjectConfigs(); len(projects) != 1 || projects[0].Name != "Renamed" || projects[0].Revision != saved2.Revision {
		t.Fatalf("projection after second save = %+v", projects)
	}
	if err := st.SetPlatformProjectionDesired(saved2.Revision + 5); err != nil {
		t.Fatalf("SetPlatformProjectionDesired: %v", err)
	}
	if desired, _, _ := st.PlatformProjectionDesired(); desired != saved2.Revision+5 {
		t.Fatalf("desired after explicit set = %d", desired)
	}
}
