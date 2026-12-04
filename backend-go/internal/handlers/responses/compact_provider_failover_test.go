package responses

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
)

func TestLocalCompactionRetriesEligibleUpstreamFailuresWithAnotherKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"rate limited", http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"retry later"}}`},
		{"invalid completion payload", http.StatusOK, "incomplete JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, keys := callCompactionWithFirstAttempt(t, tc.status, tc.body)
			if response.Code != http.StatusOK || len(keys) != 2 || keys[0] == keys[1] {
				t.Fatalf("compaction response = %d %s, attempts=%v", response.Code, response.Body.String(), keys)
			}
			if !slices.Contains(keys, "Bearer fixture-first") || !slices.Contains(keys, "Bearer fixture-second") {
				t.Fatalf("expected one request per configured key, got %v", keys)
			}
			var result types.ResponsesResponse
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatalf("decode failed-over response: %v", err)
			}
			if len(result.Output) != 1 || result.Output[0].Type != "compaction" || result.Output[0].EncryptedContent != "Use the backup summary." {
				t.Errorf("unexpected compaction output from second attempt: %+v", result.Output)
			}
		})
	}
}

func TestLocalCompactionReturnsInvalidRequestsWithoutTryingAnotherKey(t *testing.T) {
	const invalid = `{"error":{"code":"invalid_request","message":"Schema validation failed: message role must be assistant"}}`
	response, keys := callCompactionWithFirstAttempt(t, http.StatusBadRequest, invalid)
	if response.Code != http.StatusBadRequest || len(keys) != 1 || !strings.Contains(response.Body.String(), "Schema validation failed: message role must be assistant") {
		t.Fatalf("nonretryable compaction = %d %s, requests=%d", response.Code, response.Body.String(), len(keys))
	}
}

func callCompactionWithFirstAttempt(t *testing.T, firstStatus int, firstBody string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	var mu sync.Mutex
	var keys []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Authorization"))
		first := len(keys) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.WriteHeader(firstStatus)
			_, _ = io.WriteString(w, firstBody)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chatcmpl_fallback","model":"test-model","choices":[{"message":{"role":"assistant","content":"Use the backup summary."},"finish_reason":"stop"}],"usage":{"prompt_tokens":14,"completion_tokens":6,"total_tokens":20}}`)
	}))
	t.Cleanup(upstream.Close)
	router := newResponsesTestRouter(t, config.UpstreamConfig{
		Name: "compaction-failover", ServiceType: "openai", Status: "active", BaseURL: upstream.URL,
		APIKeys: []string{"fixture-first", "fixture-second"},
	}, session.NewSessionManager(time.Hour, 100, 10000))
	const body = `{"model":"test-model","input":[{"type":"message","role":"user","content":"Summarize the decisions made so far."},{"type":"compaction_trigger"}]}`
	result := performResponsesHandlerRequest(t, router, body)
	mu.Lock()
	defer mu.Unlock()
	return result, slices.Clone(keys)
}
