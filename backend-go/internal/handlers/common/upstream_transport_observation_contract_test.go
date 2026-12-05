package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestUpstreamTransportFailureRecordsBoundEndpointBeforeFailover(t *testing.T) {
	const first, second, channelUID = "fixture-primary", "fixture-secondary", "fixture-transport"
	const body = `{"model":"fixture-model","messages":[{"role":"user","content":"Read the note."}]}`
	var primaryCalls, backupCalls atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryCalls.Add(1)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, "fixture transport unavailable", http.StatusInternalServerError)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(primary.Close)
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		backupCalls.Add(1)
		if request.Header.Get("X-Fixture-Key") != second {
			http.Error(w, "incorrect fixture binding", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"fixture":"ready"}`)
	}))
	t.Cleanup(backup.Close)
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: channelUID, Status: "active", ServiceType: "claude",
		BaseURLs: []string{primary.URL, backup.URL}, APIKeys: []string{first, second},
		APIKeyConfigs: []config.APIKeyConfig{{Key: first, BaseURL: primary.URL}, {Key: second, BaseURL: backup.URL}},
	})
	t.Cleanup(cleanup)
	channel := cfg.GetConfig().Upstream[0]
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	oldHook := notifyEndpointResultHook
	t.Cleanup(func() { SetNotifyEndpointResultHook(oldHook) })
	type observation struct {
		uid     string
		success bool
	}
	var observations []observation
	SetNotifyEndpointResultHook(func(uid string, success bool) { observations = append(observations, observation{uid, success}) })
	var failedURLs []string
	handled, key, index, failover, _, err := TryUpstreamWithAllKeys(
		ctx, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
		BuildDefaultURLResults([]string{primary.URL, backup.URL}), []byte(body), nil, false,
		func(up *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(up, failed, "Messages")
		},
		buildFixtureTransportRequest, nil, func(url string) { failedURLs = append(failedURLs, url) }, nil,
		func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
			defer func() { _ = resp.Body.Close() }()
			return nil, PassthroughResponse(c, resp)
		}, "fixture-model", "", 0, nil,
	)
	require.NoError(t, err)
	require.Nil(t, failover)
	require.True(t, handled)
	require.Equal(t, second, key)
	require.Equal(t, 1, index)
	require.EqualValues(t, 1, primaryCalls.Load())
	require.EqualValues(t, 1, backupCalls.Load())
	require.Equal(t, []string{primary.URL}, failedURLs)
	require.JSONEq(t, `{"fixture":"ready"}`, recorder.Body.String())
	require.Equal(t, []observation{
		{autopilot.GenerateEndpointUID(channelUID, primary.URL, autopilot.KeyHashFromAPIKey(first)), false},
		{autopilot.GenerateEndpointUID(channelUID, backup.URL, autopilot.KeyHashFromAPIKey(second)), true},
	}, observations)
}

func buildFixtureTransportRequest(c fiber.Ctx, up *config.UpstreamConfig, key string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, up.BaseURL, strings.NewReader(`{"model":"fixture-model"}`))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Fixture-Key", key)
	return req, nil
}
