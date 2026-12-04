package common

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/warmup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	streamOutcomeModel   = "fixture-model"
	streamOutcomeKey     = "fixture-primary"
	streamOutcomeBackup  = "fixture-backup"
	streamOutcomeSuccess = `{"type":"content_block_delta","delta":{"type":"text_delta","text":"result"}}`
)

func TestUpstreamStreamRejectionReturnsClientErrorWithoutRetry(t *testing.T) {
	result := runUpstreamStreamOutcome(t, `{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Input exceeds the model window"}}`)
	require.True(t, result.handled)
	var rejected *UpstreamRequestRejectedError
	require.ErrorAs(t, result.err, &rejected)
	assert.Nil(t, result.failover)
	assert.Empty(t, result.key)
	assert.Equal(t, []string{streamOutcomeKey}, result.attempts)
	assert.Empty(t, result.failedURLs)
	assert.Equal(t, http.StatusBadRequest, result.response.Code)
	assert.Equal(t, "invalid_request_error", gjson.Get(result.response.Body.String(), "error.type").String())
	assert.Equal(t, "context_length_exceeded", gjson.Get(result.response.Body.String(), "error.code").String())
	assert.Equal(t, "Input exceeds the model window", gjson.Get(result.response.Body.String(), "error.message").String())
	assert.Equal(t, metrics.CircuitStateClosed, result.circuit)
}

func TestUpstreamStreamBalanceFailureRestrictsOnlyAttemptedModel(t *testing.T) {
	result := runUpstreamStreamOutcome(t, `{"type":"error","error":{"type":"insufficient_balance","message":"Insufficient balance, quota resets at 2035-01-02T03:04:05Z"}}`)
	require.NoError(t, result.err)
	require.True(t, result.handled)
	assert.Nil(t, result.failover)
	assert.Equal(t, streamOutcomeBackup, result.key)
	assert.Equal(t, []string{streamOutcomeKey, streamOutcomeBackup}, result.attempts)
	assert.Len(t, result.failedURLs, 1)
	assert.Equal(t, http.StatusOK, result.response.Code)
	assert.Equal(t, "result", result.response.Body.String())
	assert.Contains(t, result.channel.APIKeys, streamOutcomeKey)
	assert.True(t, result.channel.IsKeyModelDisabledNow(streamOutcomeKey, streamOutcomeModel, time.Now()))
	assert.False(t, result.channel.IsKeyModelDisabledNow(streamOutcomeKey, "other-model", time.Now()))
}

func TestUpstreamStreamAuthenticationFailureRemovesCredential(t *testing.T) {
	result := runUpstreamStreamOutcome(t, `{"type":"error","error":{"type":"invalid_api_key","message":"Invalid API key provided"}}`)
	require.NoError(t, result.err)
	require.True(t, result.handled)
	assert.Nil(t, result.failover)
	assert.Equal(t, streamOutcomeBackup, result.key)
	assert.Equal(t, []string{streamOutcomeKey, streamOutcomeBackup}, result.attempts)
	assert.Equal(t, "result", result.response.Body.String())
	assert.Equal(t, []string{streamOutcomeBackup}, result.channel.APIKeys)
}

type upstreamStreamOutcome struct {
	handled    bool
	key        string
	failover   *FailoverError
	err        error
	response   *httptest.ResponseRecorder
	attempts   []string
	failedURLs []string
	channel    config.UpstreamConfig
	circuit    metrics.CircuitState
}

func runUpstreamStreamOutcome(t *testing.T, initialEvent string) upstreamStreamOutcome {
	t.Helper()
	var mu sync.Mutex
	var attempts []string
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := req.Header.Get("X-Fixture-Key")
		mu.Lock()
		attempts = append(attempts, key)
		mu.Unlock()
		event := streamOutcomeSuccess
		if key == streamOutcomeKey {
			event = initialEvent
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		if key == streamOutcomeBackup {
			_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		}
	}))
	t.Cleanup(local.Close)

	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "stream outcome fixture", ChannelUID: "stream-outcome-fixture", BaseURL: local.URL,
		APIKeys: []string{streamOutcomeKey, streamOutcomeBackup}, Status: "active", ServiceType: "claude",
		SupportedModels: []string{streamOutcomeModel, "other-model"},
	})
	t.Cleanup(cleanup)

	w := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(w)
	body := []byte(`{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"Find this book"}]}`)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body))))
	up := cfg.GetConfig().Upstream[0]
	var failedURLs []string
	handled, key, _, failover, _, err := TryUpstreamWithAllKeys(
		c, config.NewEnvConfig(), cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &up,
		[]warmup.URLLatencyResult{{URL: local.URL, OriginalIdx: 0}}, body, nil, true,
		func(upstream *config.UpstreamConfig, failedKeys map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(upstream, failedKeys, "Messages")
		},
		func(c fiber.Ctx, upstream *config.UpstreamConfig, key string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, strings.NewReader(string(body)))
			if err == nil {
				req.Header.Set("X-Fixture-Key", key)
			}
			return req, err
		}, func(string) {}, func(url string) { failedURLs = append(failedURLs, url) }, nil,
		readUpstreamStreamOutcome, streamOutcomeModel, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
	)
	mu.Lock()
	defer mu.Unlock()
	return upstreamStreamOutcome{
		handled: handled, key: key, failover: failover, err: err,
		response: w, attempts: append([]string(nil), attempts...), failedURLs: failedURLs,
		channel: cfg.GetConfig().Upstream[0], circuit: mm.GetKeyCircuitState(local.URL, streamOutcomeKey, "claude"),
	}
}

func readUpstreamStreamOutcome(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	frame, _, _ := strings.Cut(string(body), "\n\n")
	data := strings.TrimSpace(strings.TrimPrefix(frame, "data: "))
	if rejected := RequestSideStreamError(data); rejected != nil {
		return nil, fmt.Errorf("preflight: %w", rejected)
	}
	if reason, message, recoverAt, _ := DetectStreamDataError(data); reason != "" {
		return nil, &ErrBlacklistKey{Reason: reason, Message: message, RecoverAt: recoverAt}
	}
	httpbridge.Text(c, http.StatusOK, "%s", gjson.Get(data, "delta.text").String())
	return nil, nil
}
