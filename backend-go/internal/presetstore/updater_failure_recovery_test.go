package presetstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckOnceLeavesStoreUnchangedWhenCachePublicationFails(t *testing.T) {
	current := validBundle()
	current.ModelRegistry = validModelRegistryPreset()
	current.ChannelPresets = validChannelPresetsPreset()
	current.BuiltinModelsManifests = validBuiltinManifestPreset()
	proposed := cloneBundle(current)
	proposed.DataVersion = "2026.07.10-2"
	source := newPresetTestServer(t, proposed, presetTestServerOptions{})
	t.Cleanup(source.Close)
	parent := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(parent, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	store := NewPresetStore(current)
	updater := NewPresetUpdater(store, UpdaterConfig{
		IndexURL: source.URL + "/index.json", AllowInsecureForTesting: true,
		CacheDir: parent,
	})
	if err := updater.CheckOnce(t.Context()); err == nil || !strings.Contains(err.Error(), "[PresetUpdater-Cache]") {
		t.Fatalf("CheckOnce() = %v, want cache publication error", err)
	}
	if status := updater.Status(); status.LastError == "" || status.LastSuccessAt != nil || status.Checking {
		t.Fatalf("failed check status = %+v", status)
	}
	if got := store.DataVersion(); got != current.DataVersion {
		t.Fatalf("failed check replaced active version with %q", got)
	}
	if data, err := os.ReadFile(parent); err != nil || string(data) != "retained" {
		t.Fatalf("cache publication changed occupied path: %q, %v", data, err)
	}
}

func TestPresetUpdaterRetriesFailedSourceUntilStopped(t *testing.T) {
	ready := make(chan struct{})
	var requests atomic.Int32
	var signal sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fixture outage", http.StatusServiceUnavailable)
		if requests.Add(1) >= 3 {
			signal.Do(func() { close(ready) })
		}
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store := NewPresetStore(validBundle())
	before := store.DataVersion()
	updater := NewPresetUpdater(store, UpdaterConfig{
		Enabled: true, IndexURL: server.URL, AllowInsecureForTesting: true, Interval: 10 * time.Millisecond,
	})
	updater.Start(ctx)
	t.Cleanup(updater.Stop)
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("updater did not retry the unavailable source")
	}
	updater.Stop()
	status := updater.Status()
	if status.Running || status.Checking || status.LastSuccessAt != nil || status.LastError == "" {
		t.Fatalf("stopped updater status after source failures = %+v", status)
	}
	if got := store.DataVersion(); got != before {
		t.Fatalf("source failures changed active version to %q", got)
	}
}
