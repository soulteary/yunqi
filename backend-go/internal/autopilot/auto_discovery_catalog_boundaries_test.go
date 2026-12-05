package autopilot

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/presetstore"
	"github.com/stretchr/testify/require"
)

func TestAutoDiscoveryUsesBuiltinCatalogForFailedOrEmptyModelsResponses(t *testing.T) {
	const model, key = "fixture-builtin-model", "fixture-discovery-key"
	for _, test := range []struct {
		name         string
		disableProbe bool
		status       int
		body         string
		source       string
	}{
		{"static catalog", true, http.StatusInternalServerError, ``, ModelDiscoverySourceBuiltinManifest},
		{"unavailable catalog", false, http.StatusServiceUnavailable, `catalog unavailable`, ModelDiscoverySourceBuiltinFallback},
		{"empty catalog", false, http.StatusOK, `{"data":[]}`, ModelDiscoverySourceBuiltinFallback},
		{"live catalog", false, http.StatusOK, `{"data":[{"id":"fixture-live-model"}]}`, ModelDiscoverySourceModelsAPI},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+key {
					t.Errorf("unexpected models request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			}))
			t.Cleanup(site.Close)
			withTestBuiltinManifest(t, presetstore.BuiltinModelsManifestEntryPreset{
				BaseURLPattern: trimTestURLScheme(site.URL), ServiceType: "openai",
				ModelIDs: []string{model, "excluded-audio"}, ExcludeModelPatterns: []string{`^excluded-`},
				DisableProbe: test.disableProbe,
			})
			runner := &AutoDiscoveryRunner{}
			result := runner.probeEndpoint(t.Context(), site.Client(), &config.UpstreamConfig{ServiceType: "openai"}, site.URL, key)
			require.True(t, result.ProtocolOk, "%+v", result)
			require.Equal(t, test.source, result.ModelDiscoverySource)
			require.NotNil(t, result.ModelsDiscoveredAt)
			require.NotEmpty(t, result.ModelDiscoveryMessage)
			require.Equal(t, 1, result.ModelsCount)
			if test.source == ModelDiscoverySourceModelsAPI {
				require.Equal(t, []string{"fixture-live-model"}, result.Models)
			} else {
				require.Equal(t, []string{model}, result.Models)
			}
			if test.disableProbe {
				require.Zero(t, calls.Load())
			} else {
				require.EqualValues(t, 1, calls.Load())
			}
		})
	}
}

func TestAutoDiscoveryRecordsAdvertisedModelContextUnderTheExecutionProtocol(t *testing.T) {
	const uid, model, key = "fixture-context-channel", "fixture-context-model", "fixture-discovery-key"
	const advertised = 192000
	cache := config.NewChannelCompatCache()
	t.Cleanup(config.SwapSharedChannelCompatCacheForTest(cache))
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected models request %s %s", r.Method, r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"id":%q,"context_length":%d}]}`, model, advertised)
	}))
	t.Cleanup(site.Close)
	db := newTestDB(t)
	store, err := NewProfileStoreWithDB(db)
	require.NoError(t, err)
	models, err := NewModelProfileStoreWithDB(db)
	require.NoError(t, err)
	runner := &AutoDiscoveryRunner{store: store, ModelProfileStore: models}
	channel := &config.UpstreamConfig{ChannelUID: uid, BaseURL: site.URL, ServiceType: "openai", APIKeys: []string{key}}
	result := runner.probeEndpoint(t.Context(), site.Client(), channel, site.URL, key)
	require.True(t, result.ProtocolOk)
	require.Equal(t, map[string]int{model: advertised}, result.contextWindows)
	endpoint, err := runner.writeProfileForEndpoint(uid, channel, result, 2, "chat", nil)
	require.NoError(t, err)
	require.NotEmpty(t, endpoint)
	require.NoError(t, runner.flushStores())
	proven, learned := cache.LearnedContextWindow(uid, "chat", model)
	require.Zero(t, proven)
	require.Equal(t, advertised, learned)
	require.Equal(t, advertised, cache.EffectiveContextWindow(uid, "chat", model, 9000))
	require.Equal(t, 9000, cache.EffectiveContextWindow(uid, "responses", model, 9000))
}
