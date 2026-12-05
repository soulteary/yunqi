package vectors

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestVectorsConfiguredCatalogPreservesWireHeadersAndOutcome(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/catalog/v1/models" || r.Header.Get("X-Api-Key") != "fixture-catalog-key" {
			t.Errorf("provider received unexpected method, path or credential header: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Fixture-Mode") != "management" {
			t.Errorf("fixture custom header is missing")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("X-Fixture-Outcome") {
		case "unauthorized":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"fixture key rejected"}`)
		case "truncated":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"data":`)
		default:
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-embedding"}]}`)
		}
	}))
	t.Cleanup(upstream.Close)
	manager := newVectorsTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	require.NoError(t, manager.AddVectorsUpstream(config.UpstreamConfig{
		Name: "vectors-catalog-fixture", ServiceType: "openai", BaseURL: upstream.URL + "/catalog", APIKeys: []string{"fixture-active-key"},
	}))
	app := httpbridge.NewApp()
	app.Post("/channels/:id/models", GetChannelModels(manager))
	handler := httpbridge.Handler(app)
	for _, test := range []struct {
		path, body, message string
		status              int
	}{
		{"/channels/invalid/models", `{}`, "Invalid channel ID", 400},
		{"/channels/0/models", `{`, "Invalid request body", 400},
		{"/channels/989/models", `{}`, "Channel not found", 404},
		{"/channels/0/models", `{}`, "No API key provided", 400},
	} {
		res := requestVectorsManagement(handler, http.MethodPost, test.path, test.body)
		require.Equal(t, test.status, res.Code, res.Body.String())
		require.Contains(t, res.Body.String(), test.message)
	}
	require.Zero(t, calls.Load())
	for _, tc := range []struct {
		mode, message string
		status        int
	}{
		{"success", "fixture-embedding", 200},
		{"unauthorized", "Upstream API key is invalid", 400},
		{"truncated", "Failed to read response", 500},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			body := fmt.Sprintf(`{"key":"fixture-catalog-key","authHeader":"x-api-key","learnedClientFingerprint":true,"proxyPreferDirect":true,"insecureSkipVerify":false,"customHeaders":{"X-Fixture-Mode":"management","X-Fixture-Outcome":%q}}`, tc.mode)
			res := requestVectorsManagement(handler, http.MethodPost, "/channels/0/models", body)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), tc.message)
		})
	}
	require.EqualValues(t, 3, calls.Load())
}

func TestVectorsChannelMutationValidatesCapabilityAndKeepsKeyOrder(t *testing.T) {
	manager := newVectorsTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	scheduler := newVectorsTestScheduler(manager, nil)
	app := httpbridge.NewApp()
	app.Post("/channels", AddUpstream(manager))
	app.Put("/channels/:id", UpdateUpstream(manager, scheduler))
	app.Post("/channels/:id/key/:apiKey/top", MoveApiKeyToTop(manager))
	app.Post("/channels/:id/key/:apiKey/bottom", MoveApiKeyToBottom(manager))
	app.Delete("/channels/:id/key/:apiKey?", DeleteApiKey(manager))
	handler := httpbridge.Handler(app)
	const add = `{"name":"vectors-mutation","serviceType":"openai","baseUrl":"http://127.0.0.1:1/fixture","apiKeys":["fixture-one","fixture-two"]}`
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPost, "/channels", `{`).Code)
	require.Equal(t, http.StatusOK, requestVectorsManagement(handler, http.MethodPost, "/channels", add).Code)
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPut, "/channels/no", `{}`).Code)
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPut, "/channels/0", `{`).Code)
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPut, "/channels/0", `{"embeddingCapabilities":{"fixture":{"dimensions":-1}}}`).Code)
	updated := requestVectorsManagement(handler, http.MethodPut, "/channels/0", `{"name":"vectors-renamed","embeddingCapabilities":{"fixture":{"dimensions":256}}}`)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	require.Equal(t, 256, manager.GetConfig().VectorsUpstream[0].EmbeddingCapabilities["fixture"].Dimensions)

	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPost, "/channels/939/key/missing/top", `{}`).Code)
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodPost, "/channels/939/key/missing/bottom", `{}`).Code)
	require.Equal(t, http.StatusOK, requestVectorsManagement(handler, http.MethodPost, "/channels/0/key/fixture-two/top", `{}`).Code)
	require.Equal(t, []string{"fixture-two", "fixture-one"}, manager.GetConfig().VectorsUpstream[0].APIKeys)
	require.Equal(t, http.StatusOK, requestVectorsManagement(handler, http.MethodPost, "/channels/0/key/fixture-two/bottom", `{}`).Code)
	require.Equal(t, []string{"fixture-one", "fixture-two"}, manager.GetConfig().VectorsUpstream[0].APIKeys)
	require.Equal(t, http.StatusBadRequest, requestVectorsManagement(handler, http.MethodDelete, "/channels/0/key", "").Code)
	require.Equal(t, http.StatusNotFound, requestVectorsManagement(handler, http.MethodDelete, "/channels/939/key/missing", "").Code)
	require.Equal(t, http.StatusOK, requestVectorsManagement(handler, http.MethodDelete, "/channels/0/key/fixture-two", "").Code)
	require.Equal(t, []string{"fixture-one"}, manager.GetConfig().VectorsUpstream[0].APIKeys)
}

func TestVectorsEmbeddingPayloadRejectsInvalidStructuredSuccess(t *testing.T) {
	for _, body := range []string{`{`, `null`, `{}`, `{"data":{}}`, `{"data":[5]}`, `{"data":[{}]}`, `{"data":[{"embedding":"not-vector"}]}`} {
		require.ErrorIs(t, validateEmbeddingsResponse([]byte(body)), common.ErrInvalidResponseBody, body)
	}
	require.NoError(t, validateEmbeddingsResponse([]byte(`{"data":[{"embedding":[1,-2.5],"index":0}]}`)))
	require.Nil(t, extractEmbeddingsUsage([]byte(`{"usage":[]}`)))
	require.Nil(t, extractEmbeddingsUsage([]byte(`{"usage":{"prompt_tokens":0,"total_tokens":0}}`)))
}

func TestVectorsPingsUseCatalogURLAndConfiguredHeaders(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/vectors/v1/models" || r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != "fixture-ping-key" || r.Header.Get("X-Fixture-Ping") != "enabled" {
			t.Errorf("unexpected vectors ping request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(server.Close)
	manager := newVectorsTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	require.NoError(t, manager.AddVectorsUpstream(config.UpstreamConfig{
		Name: "fixture-vectors-ping", ServiceType: "openai", BaseURL: server.URL + "/vectors",
		APIKeys: []string{"fixture-ping-key"}, CustomHeaders: map[string]string{"X-Fixture-Ping": "enabled"}, AuthHeader: "x-api-key",
	}))
	app := httpbridge.NewApp()
	app.Get("/ping", PingAllChannels(manager))
	app.Get("/ping/:id", PingChannel(manager))
	handler := httpbridge.Handler(app)
	single := requestVectorsManagement(handler, http.MethodGet, "/ping/0", "")
	require.Equal(t, http.StatusOK, single.Code, single.Body.String())
	require.Contains(t, single.Body.String(), `"success":true`)
	all := requestVectorsManagement(handler, http.MethodGet, "/ping", "")
	require.Equal(t, http.StatusOK, all.Code, all.Body.String())
	require.Contains(t, all.Body.String(), `"success":true`)
	require.EqualValues(t, 2, calls.Load())
}

func TestVectorsRejectsMalformedBodyBeforeCallingProvider(t *testing.T) {
	cfg := newVectorsTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, cfg.Close()) })
	cfg.CloseWatcher()
	scheduler := newVectorsTestScheduler(cfg, nil)
	for _, tc := range []struct{ input, code string }{
		{"", "missing_body"},
		{`{`, "invalid_json"},
		{`null`, "invalid_json"},
		{`{"model":"fixture","input":null}`, "missing_parameter"},
	} {
		response := serveVectorsEmbeddingRequest(cfg, scheduler, tc.input)
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), tc.code)
	}
	response := serveVectorsEmbeddingRequest(cfg, nil, `{"model":"fixture","input":"local"}`)
	require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
}

func requestVectorsManagement(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}
