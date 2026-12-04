package chat

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/httpclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatEntryRejectsInvalidRequestsBeforeRouting(t *testing.T) {
	router := newChatTestRouterWithUpstreams(t, nil)
	for _, tc := range []struct {
		name, key, body, detail string
		status                  int
	}{
		{"missing authorization", "", `{"model":"fixture-model"}`, "", http.StatusUnauthorized},
		{"oversize", "secret-key", strings.Repeat("x", 1024*1024+1), "", http.StatusRequestEntityTooLarge},
		{"invalid JSON", "secret-key", `{"model":`, `"code":"invalid_json"`, http.StatusBadRequest},
		{"missing model", "secret-key", `{"messages":[]}`, `"code":"missing_parameter"`, http.StatusBadRequest},
		{"no upstream", "secret-key", `{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`, `"code":"service_unavailable"`, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			recorder := httptest.NewRecorder()
			httpbridge.Handler(router).ServeHTTP(recorder, req)
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			if tc.detail != "" {
				assert.Contains(t, recorder.Body.String(), tc.detail)
			}
		})
	}
}

func TestChatRoutingFallsBackAfterProviderFailure(t *testing.T) {
	const request = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}]}`
	const problem = `{"error":{"message":"fixture provider unavailable","type":"server_error"}}`
	const reply = `{"id":"chatcmpl_fixture","model":"fixture-model","choices":[{"message":{"role":"assistant","content":"fixture backup reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`
	for _, useBackup := range []bool{false, true} {
		name := "single route exhaustion"
		if useBackup {
			name = "ordered fallback"
		}
		t.Run(name, func(t *testing.T) {
			localProvider := func(status int, body string, hits *atomic.Int32) string {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					assert.Equal(t, "/v1/chat/completions", r.URL.Path)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, body)
				}))
				t.Cleanup(server.Close)
				return server.URL
			}
			var primaryHits, backupHits atomic.Int32
			channels := []config.UpstreamConfig{{
				Name: "fixture-primary", ChannelUID: "fixture-primary", ServiceType: "openai", Status: "active", Priority: 1,
				BaseURL: localProvider(http.StatusBadGateway, problem, &primaryHits), APIKeys: []string{"fixture-primary-key"}, AllowUnknownContext: true,
			}}
			if useBackup {
				channels = append(channels, config.UpstreamConfig{
					Name: "fixture-backup", ChannelUID: "fixture-backup", ServiceType: "openai", Status: "active", Priority: 2,
					BaseURL: localProvider(http.StatusOK, reply, &backupHits), APIKeys: []string{"fixture-backup-key"}, AllowUnknownContext: true,
				})
			}
			got := performChatHandlerRequest(t, newChatTestRouterWithUpstreams(t, channels), request)
			assert.EqualValues(t, 1, primaryHits.Load())
			if useBackup {
				require.Equal(t, http.StatusOK, got.Code, got.Body.String())
				assert.EqualValues(t, 1, backupHits.Load())
				assert.Contains(t, got.Body.String(), "fixture backup reply")
				assert.NotContains(t, got.Body.String(), "fixture provider unavailable")
			} else {
				require.Equal(t, http.StatusBadGateway, got.Code, got.Body.String())
				assert.Contains(t, got.Body.String(), "fixture provider unavailable")
			}
		})
	}
}

func TestChatExhaustionPreservesBudgetEgressAndUpstreamErrors(t *testing.T) {
	const problem = `{"error":{"message":"fixture upstream response"}}`
	for _, scope := range []struct {
		name, defaultMessage string
		reply                func(fiber.Ctx, *common.FailoverError, error)
	}{
		{"channels", "All channels failed", handleAllChannelsFailed},
		{"keys", "All API keys failed", handleAllKeysFailed},
	} {
		for _, tc := range []struct {
			name     string
			upstream *common.FailoverError
			failure  error
			status   int
			body     string
		}{
			{"budget", nil, entrybudget.ErrQuota, http.StatusTooManyRequests, "entry_budget_exceeded"},
			{"egress", nil, &httpclient.EgressError{Stage: "fixture", Err: errors.New("private implementation detail")}, http.StatusServiceUnavailable, "network_egress_unavailable"},
			{"upstream", &common.FailoverError{Status: http.StatusBadGateway, Body: []byte(problem)}, nil, http.StatusBadGateway, "fixture upstream response"},
			{"fallback", nil, nil, http.StatusServiceUnavailable, scope.defaultMessage},
			{"ordinary transport error", nil, errors.New("fixture transport unavailable"), http.StatusServiceUnavailable, "fixture transport unavailable"},
		} {
			t.Run(scope.name+" "+tc.name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
				scope.reply(c, tc.upstream, tc.failure)
				assert.Equal(t, tc.status, recorder.Code)
				assert.Contains(t, recorder.Body.String(), tc.body)
				assert.NotContains(t, recorder.Body.String(), "private implementation detail")
			})
		}
	}
}
