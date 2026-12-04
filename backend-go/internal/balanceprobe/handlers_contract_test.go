package balanceprobe

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/quota"
	"github.com/stretchr/testify/require"
)

func TestBalanceMonitoringViewKeepsRateWindowsAndQuotaProvenance(t *testing.T) {
	const channelID = "fixture-chat"
	now := time.Now().UTC().Truncate(time.Millisecond)
	store := newFakeStore()
	require.NoError(t, store.UpsertKeyHealth(metrics.KeyHealthRecord{
		ChannelType: "chat", ChannelID: channelID, KeyMask: "masked-fixture", CheckKind: CheckKindBalance, LastStatus: "ok",
		LastCheckAt: now, Detail: `{"provider":"newapi_token","remaining":70,"rateWindows":[{"window":"hour","limit":100,"used":30,"remaining":70},{"window":"day","limit":300,"used":30,"remaining":270,"resetAtMs":1700000000000}]}`,
	}))
	require.NoError(t, store.UpsertKeyHealth(metrics.KeyHealthRecord{
		ChannelType: "chat", ChannelID: channelID, KeyMask: "hidden-from-balance", CheckKind: "l1", LastStatus: "ok", LastCheckAt: now,
	}))
	truth := quota.NewManager()
	truth.UpdateChannelProviderAPI(channelID, "fixture-account", []quota.Value{
		{Dimension: quota.DimTokens, Limit: floatPtr(100), Used: floatPtr(30), Remaining: floatPtr(70), Unit: "tokens", ObservedAtMs: now.UnixMilli()},
	}, nil)
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{ChannelUID: channelID, AutoManagedKind: "new_api"}}}
	manager := NewManager(func() config.Config { return cfg }, store, truth, Options{})

	app := httpbridge.NewApp()
	app.Get("/channels/:id/balance", manager.ChannelBalanceHandler("chat"))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		id   string
		code int
	}{
		{"bad", http.StatusBadRequest},
		{"42", http.StatusNotFound},
		{"0", http.StatusOK},
	} {
		t.Run(tc.id, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/channels/"+tc.id+"/balance", nil))
			require.Equal(t, tc.code, recorder.Code, recorder.Body.String())
			if tc.code != http.StatusOK {
				return
			}
			var view ChannelBalanceView
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &view))
			require.Equal(t, channelID, view.ChannelUID)
			require.Equal(t, "chat", view.ChannelType)
			require.Len(t, view.Records, 1)
			record := view.Records[0]
			require.Equal(t, "masked-fixture", record.KeyMask)
			require.Equal(t, now.UnixMilli(), record.LastCheckAt)
			require.Equal(t, "newapi_token", record.Detail.Provider)
			require.Equal(t, floatPtr(70), record.Detail.Remaining)
			require.Empty(t, record.Detail.RateWindows)
			require.Len(t, record.RateWindows, 2)
			require.Equal(t, rateWindowView{Window: "hour", Limit: 100, Used: 30, Remaining: 70}, record.RateWindows[0])
			require.Equal(t, int64(1700000000000), record.RateWindows[1].ResetAtMs)
			require.Len(t, view.QuotaValues, 1)
			require.Equal(t, string(quota.SourceProviderAPI), view.QuotaValues[0].Source)
			require.Equal(t, floatPtr(70), view.QuotaValues[0].Remaining)
		})
	}
}

func TestBalanceMonitoringManualCheckReportsQueueState(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/usage/token/" {
			http.NotFound(w, request)
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tokenUsageJSON(1000000, 200000, 800000, false)))
		case <-request.Context().Done():
		}
	}))
	defer upstream.Close()
	enabled := false
	cfg := config.Config{VectorsUpstream: []config.UpstreamConfig{{
		BalanceCheck: &config.ChannelBalanceCheckConfig{Enabled: &enabled, Provider: config.BalanceProviderNewapiToken},
		ChannelUID:   "balance-queue-fixture", BaseURL: upstream.URL, APIKeys: []string{"fixture-key"}, AutoManagedKind: "new_api",
	}}}
	store := newFakeStore()
	manager := NewManager(func() config.Config { return cfg }, store, nil, Options{})
	manager.Start()
	defer manager.Stop()
	defer unblock()

	app := httpbridge.NewApp()
	app.Post("/channels/:id/balance/check", manager.TriggerChannelBalanceCheckHandler("vectors"))
	handler := httpbridge.Handler(app)
	trigger := func(id string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/channels/"+id+"/balance/check", nil))
		return recorder
	}
	require.Equal(t, http.StatusBadRequest, trigger("bad").Code)
	require.Equal(t, http.StatusNotFound, trigger("7").Code)
	first := trigger("0")
	require.Equal(t, http.StatusAccepted, first.Code, first.Body.String())
	require.Contains(t, first.Body.String(), `"queued":true`)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("accepted check did not contact the local upstream")
	}
	repeated := trigger("0")
	require.Equal(t, http.StatusAccepted, repeated.Code, repeated.Body.String())
	require.Contains(t, repeated.Body.String(), `"queued":false`)
	unblock()
	require.Eventually(t, func() bool {
		records, _ := store.GetKeyHealthForChannel("vectors", "balance-queue-fixture")
		return len(records) == 1 && records[0].LastStatus == "ok"
	}, 3*time.Second, 5*time.Millisecond, "manual check did not finish")
	manager.Stop()
	require.Contains(t, trigger("0").Body.String(), `"queued":false`)
}
