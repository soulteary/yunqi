package autopilot

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLocalRuntimeStoreReopensProfilesAndSkipsMalformedRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "runtime.sqlite")
	profile := &LocalModelRuntimeProfile{
		RuntimeUID: "fixture-valid", RuntimeType: RuntimeTypeOllama,
		BaseURL: "http://127.0.0.1:11434", DiscoveredModels: []string{"fixture-model"}, Status: LocalRuntimeHealthy,
	}
	store, err := NewLocalRuntimeStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.ErrorContains(t, store.Upsert(&LocalModelRuntimeProfile{}), "runtime_uid")
	require.NoError(t, store.Upsert(profile))
	require.NoError(t, store.Close())
	require.Error(t, store.db.Ping())

	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`INSERT INTO autopilot_local_runtimes
		(runtime_uid, runtime_type, base_url, profile_json, updated_at) VALUES (?, ?, ?, ?, ?)`,
		"fixture-invalid", "ollama", "http://127.0.0.1:11434", "{invalid json", time.Now().UTC().Format(time.RFC3339))
	require.NoError(t, err)

	reopened, err := NewLocalRuntimeStoreWithDB(db)
	require.NoError(t, err)
	require.Equal(t, profile, reopened.Get(profile.RuntimeUID))
	require.Nil(t, reopened.Get("fixture-invalid"))
	require.Len(t, reopened.ListAll(), 1)
	require.NoError(t, reopened.Close())
	require.NoError(t, db.Ping())
}

func TestLocalRuntimeStoreReportsDatabaseUnavailable(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, []byte("fixture file"), 0600))
	store, err := NewLocalRuntimeStore(filepath.Join(file, "runtime.sqlite"))
	require.Nil(t, store)
	require.Error(t, err)
	store, err = NewLocalRuntimeStore(file)
	require.Nil(t, store)
	require.Error(t, err)

	store = newTestLocalRuntimeStore(t)
	require.NoError(t, store.Upsert(&LocalModelRuntimeProfile{RuntimeUID: "fixture-unsaved"}))
	require.NoError(t, store.db.Close())
	require.ErrorContains(t, store.Flush(), "database is closed")
	require.ErrorContains(t, store.Delete("fixture-unsaved"), "database is closed")
	require.ErrorContains(t, store.loadAll(), "database is closed")
}

func TestProbeRuntimeRejectsIncompleteAndMalformedCatalogs(t *testing.T) {
	tests := []struct {
		name        string
		runtime     RuntimeType
		path        string
		body        string
		contentSize string
		wantError   string
	}{
		{"ollama malformed JSON", RuntimeTypeOllama, "/api/tags", `{bad`, "", "ollama /api/tags"},
		{"openai invalid data type", RuntimeTypeOpenAICompatible, "/v1/models", `{"data":"invalid"}`, "", "/v1/models"},
		{"incomplete body", RuntimeTypeLMStudio, "/v1/models", `{"data":[]}`, "500", "unexpected EOF"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != test.path || r.Method != http.MethodGet {
					t.Errorf("probe request = %s %s, want GET %s", r.Method, r.URL.Path, test.path)
				}
				if test.contentSize != "" {
					w.Header().Set("Content-Length", test.contentSize)
				}
				_, _ = fmt.Fprint(w, test.body)
			}))
			t.Cleanup(server.Close)
			old := time.Now().Add(-time.Hour)
			profile := &LocalModelRuntimeProfile{
				RuntimeType: test.runtime, BaseURL: server.URL + "/",
				Status: LocalRuntimeHealthy, DiscoveredModels: []string{"stale-model"}, LastProbeAt: &old,
			}
			require.ErrorContains(t, ProbeRuntime(t.Context(), profile), test.wantError)
			require.Equal(t, LocalRuntimeUnavailable, profile.Status)
			require.Empty(t, profile.DiscoveredModels)
			require.NotNil(t, profile.LastProbeAt)
			require.True(t, profile.LastProbeAt.After(old))
		})
	}
	invalid := &LocalModelRuntimeProfile{BaseURL: "://invalid", Status: LocalRuntimeUnknown}
	require.Error(t, ProbeRuntime(t.Context(), invalid))
	require.Equal(t, LocalRuntimeUnknown, invalid.Status)
	require.Nil(t, invalid.LastProbeAt)
}
