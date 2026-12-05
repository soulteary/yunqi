package presetstore

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPresetUpdaterKeepsActiveBundleWhenSourceReceiptCannotBeSaved(t *testing.T) {
	active := pricedTestBundle("2026.07.10-1", 1)
	candidate := pricedTestBundle("2026.07.10-2", 1)
	server := newPresetTestServer(t, candidate, presetTestServerOptions{})
	t.Cleanup(server.Close)
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, priceReviewFile), 0700))
	store := NewPresetStore(active)
	updater := NewPresetUpdater(store, UpdaterConfig{
		IndexURL: server.URL + "/index.json", CacheDir: dir, AllowInsecureForTesting: true,
	})
	require.Error(t, updater.CheckOnce(t.Context()))
	require.Equal(t, active.DataVersion, store.DataVersion())
	require.Equal(t, "source_check_failed", updater.Status().LastError)
	require.Nil(t, updater.Status().LastSuccessAt)
	cached, err := LoadCache(dir)
	require.NoError(t, err)
	require.Equal(t, candidate.DataVersion, cached.DataVersion)
	require.ErrorContains(t, updater.LoadCacheAtStartup(), "invalid price review file")
	require.Equal(t, active.DataVersion, store.DataVersion())
}

func TestPresetUpdaterRejectsMetadataCacheWhenPricingCannotBeCompared(t *testing.T) {
	for _, duplicateIn := range []string{"active", "cached"} {
		t.Run(duplicateIn, func(t *testing.T) {
			active := pricedTestBundle("2026.07.10-1", 1)
			cached := pricedTestBundle("2026.07.10-2", 1)
			invalid := cached
			if duplicateIn == "active" {
				invalid = active
			}
			base := invalid.ModelRegistry.UpstreamCapabilities[0]
			invalid.ModelRegistry.UpstreamCapabilities = append(invalid.ModelRegistry.UpstreamCapabilities, base)
			dir := t.TempDir()
			require.NoError(t, SaveCache(dir, cached))
			store := NewPresetStore(active)
			updater := NewPresetUpdater(store, UpdaterConfig{CacheDir: dir})
			require.ErrorContains(t, updater.LoadCacheAtStartup(), "duplicate model pricing pattern")
			require.Equal(t, active.DataVersion, store.DataVersion())
			require.False(t, updater.Status().CacheValid)
		})
	}
}

func TestPresetUpdaterRejectsInvalidSourceFreshnessAndIncompleteSignature(t *testing.T) {
	for _, test := range []struct {
		name, key, error string
		maxAge           time.Duration
	}{
		{name: "negative source age", maxAge: -time.Second, error: "invalid preset source freshness durations"},
		{name: "signing key without signature", key: "fixture-signing-key", error: "preset index signing key has no signature"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const indexURL = "https://fixture-preset.invalid/index.json"
			active := validBundle()
			bytes := mustJSON(t, PresetIndex{
				SigningKeyID: test.key, SchemaVersion: CurrentSchemaVersion, DataVersion: "2026.07.10-2",
			})
			store := NewPresetStore(active)
			updater := NewPresetUpdater(store, UpdaterConfig{
				IndexURL: indexURL, SourceMaxAge: test.maxAge,
				HTTPClient: &http.Client{Transport: presetReloadTransport(func(req *http.Request) (*http.Response, error) {
					require.Equal(t, indexURL, req.URL.String())
					return presetReloadResponse(string(bytes), http.StatusOK), nil
				})},
			})
			require.ErrorContains(t, updater.CheckOnce(t.Context()), test.error)
			require.Equal(t, active.DataVersion, store.DataVersion())
			require.Equal(t, "source_check_failed", updater.Status().LastError)
		})
	}
}
