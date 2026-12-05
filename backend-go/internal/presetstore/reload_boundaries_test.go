package presetstore

import (
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type presetReloadTransport func(*http.Request) (*http.Response, error)

func (f presetReloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func presetReloadResponse(body string, status int) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestPresetUpdaterRejectsInvalidInventoryBeforePublishing(t *testing.T) {
	const indexURL = "https://fixture-preset.invalid/index.json"
	transportError := errors.New("fixture shard unavailable")
	for _, test := range []struct {
		name       string
		shard      PresetIndexShard
		shardBody  string
		shardError error
		indexBody  string
		wantError  string
	}{
		{name: "invalid index JSON", indexBody: "{", wantError: "解析 index"},
		{name: "duplicate shard kind", shard: PresetIndexShard{Kind: "subscription"}, wantError: "重复"},
		{name: "missing digest", shard: PresetIndexShard{Kind: "modelRegistry", URL: "/next.json"}, wantError: "缺少 sha256"},
		{name: "malformed shard URL", shard: PresetIndexShard{Kind: "modelRegistry", URL: "/%zz", SHA256: "fixture"}, wantError: "解析 modelRegistry shard URL"},
		{name: "shard transport failure", shard: PresetIndexShard{Kind: "modelRegistry", URL: "/next.json", SHA256: "fixture"}, shardError: transportError, wantError: transportError.Error()},
		{name: "invalid model registry JSON", shard: PresetIndexShard{Kind: "modelRegistry", URL: "/next.json"}, shardBody: "{", wantError: "解析 modelRegistry shard"},
		{name: "invalid channel preset JSON", shard: PresetIndexShard{Kind: "channelPresets", URL: "/next.json"}, shardBody: "{", wantError: "解析 channelPresets shard"},
		{name: "invalid built-in manifest JSON", shard: PresetIndexShard{Kind: "builtinManifest", URL: "/next.json"}, shardBody: "{", wantError: "解析 builtinManifest shard"},
		{name: "invalid subscription JSON", shard: PresetIndexShard{Kind: "subscriptionPreset", URL: "/next.json"}, shardBody: "{", wantError: "解析 subscriptionPreset shard"},
	} {
		t.Run(test.name, func(t *testing.T) {
			active := validBundle()
			index := PresetIndex{SchemaVersion: CurrentSchemaVersion, DataVersion: "2026.07.10-2"}
			subscription := mustJSON(t, active.Subscription)
			files := map[string]string{"/subscription.json": string(subscription), "/next.json": test.shardBody}
			if test.shardBody != "" {
				test.shard.SHA256 = sha256Hex([]byte(test.shardBody))
			}
			known := PresetIndexShard{Kind: "subscriptionPreset", URL: "/subscription.json", SHA256: sha256Hex(subscription)}
			if test.shard.Kind == "subscriptionPreset" {
				known = PresetIndexShard{Kind: "modelRegistry", URL: "/model-registry.json", SHA256: sha256Hex([]byte("{}"))}
				files["/model-registry.json"] = "{}"
			}
			index.Shards = []PresetIndexShard{{Kind: "futureExtension", URL: "/never-fetch"}, known, test.shard}
			if test.shard.Kind == "subscription" {
				index.Shards = slices.Insert(index.Shards, 0, PresetIndexShard{
					Kind: "modelRegistry", URL: "/model-registry.json", SHA256: sha256Hex([]byte("{}")),
				})
				files["/model-registry.json"] = "{}"
			}
			files["/index.json"] = string(mustJSON(t, index))
			if test.indexBody != "" {
				files["/index.json"] = test.indexBody
			}
			store := NewPresetStore(active)
			updater := NewPresetUpdater(store, UpdaterConfig{
				IndexURL: indexURL,
				HTTPClient: &http.Client{Transport: presetReloadTransport(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/next.json" && test.shardError != nil {
						return nil, test.shardError
					}
					body, ok := files[req.URL.Path]
					require.Truef(t, ok, "unexpected request to %s", req.URL.Path)
					return presetReloadResponse(body, http.StatusOK), nil
				})},
			})
			require.ErrorContains(t, updater.CheckOnce(t.Context()), test.wantError)
			require.Equal(t, active.DataVersion, store.DataVersion())
			status := updater.Status()
			require.False(t, status.Checking)
			require.NotNil(t, status.LastCheckAt)
			require.Nil(t, status.LastSuccessAt)
			require.Equal(t, "source_check_failed", status.LastError)
		})
	}
}

func TestPresetUpdaterRechecksActiveVersionBeforePublishing(t *testing.T) {
	active := validBundle()
	active.ModelRegistry = validModelRegistryPreset()
	active.ChannelPresets = validChannelPresetsPreset()
	active.BuiltinModelsManifests = validBuiltinManifestPreset()
	candidate := cloneBundle(active)
	candidate.DataVersion = "2026.07.10-2"
	newer := cloneBundle(active)
	newer.DataVersion = "2026.07.10-3"
	store := NewPresetStore(active)
	server := newPresetTestServer(t, candidate, presetTestServerOptions{})
	t.Cleanup(server.Close)
	updater := NewPresetUpdater(store, UpdaterConfig{
		IndexURL: server.URL + "/index.json", AllowInsecureForTesting: true,
		HTTPClient: &http.Client{Transport: presetReloadTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/builtin-manifest.json" {
				store.Swap(newer)
			}
			return http.DefaultTransport.RoundTrip(req)
		})},
	})
	require.NoError(t, updater.CheckOnce(t.Context()))
	require.Equal(t, newer.DataVersion, store.DataVersion())
	require.Equal(t, "embedded", updater.Status().Source)
}

func TestPresetUpdaterReportsCacheWriteFailureBeforePublishing(t *testing.T) {
	active := validBundle()
	active.ModelRegistry = validModelRegistryPreset()
	active.ChannelPresets = validChannelPresetsPreset()
	active.BuiltinModelsManifests = validBuiltinManifestPreset()
	candidate := cloneBundle(active)
	candidate.DataVersion = "2026.07.10-2"
	server := newPresetTestServer(t, candidate, presetTestServerOptions{})
	t.Cleanup(server.Close)
	store := NewPresetStore(active)
	cacheDir := filepath.Join(t.TempDir(), "fixture-cache")
	require.NoError(t, os.WriteFile(cacheDir, []byte("fixture file at cache path"), 0600))
	updater := NewPresetUpdater(store, UpdaterConfig{
		IndexURL: server.URL + "/index.json", CacheDir: cacheDir, AllowInsecureForTesting: true,
	})
	require.ErrorContains(t, updater.CheckOnce(t.Context()), "写缓存失败")
	require.Equal(t, active.DataVersion, store.DataVersion())
	require.False(t, updater.Status().CacheValid)
	require.Nil(t, updater.Status().LastSuccessAt)
}

func TestPresetUpdaterRequiresReceiptWhenReloadingWithSigningKeys(t *testing.T) {
	cacheDir := t.TempDir()
	older := validBundle()
	cached := cloneBundle(older)
	cached.DataVersion = "2026.07.10-2"
	require.NoError(t, SaveCache(cacheDir, cached))
	key, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	store := NewPresetStore(older)
	updater := NewPresetUpdater(store, UpdaterConfig{
		CacheDir: cacheDir, TrustedSigningKeys: map[string]ed25519.PublicKey{"fixture": key},
	})
	require.ErrorContains(t, updater.LoadCacheAtStartup(), "require a verified cache receipt")
	require.Equal(t, older.DataVersion, store.DataVersion())
	require.False(t, updater.Status().CacheValid)
}

func TestPresetUpdaterKeepsActiveBundleAfterInvalidReviewReload(t *testing.T) {
	for _, test := range []struct {
		name, contents, message string
	}{
		{name: "malformed review", contents: "{", message: "invalid price review cache"},
		{name: "unsupported version", contents: `{"schemaVersion":2}`, message: "unsupported price review cache version"},
		{name: "missing approved snapshot", contents: `{"schemaVersion":1,"approvedBundleHash":"fixture-missing"}`, message: "approved pricing snapshot missing from history"},
		{name: "incomplete automatic receipt", contents: `{"schemaVersion":1,"cachedSource":{}}`, message: "invalid automatic source receipt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			older := validBundle()
			cached := cloneBundle(older)
			cached.DataVersion = "2026.07.10-2"
			cacheDir := t.TempDir()
			require.NoError(t, SaveCache(cacheDir, cached))
			require.NoError(t, os.WriteFile(filepath.Join(cacheDir, priceReviewFile), []byte(test.contents), 0600))
			store := NewPresetStore(older)
			updater := NewPresetUpdater(store, UpdaterConfig{CacheDir: cacheDir})
			require.ErrorContains(t, updater.LoadCacheAtStartup(), test.message)
			require.Equal(t, older.DataVersion, store.DataVersion())
			require.False(t, updater.Status().CacheValid)
		})
	}
}
