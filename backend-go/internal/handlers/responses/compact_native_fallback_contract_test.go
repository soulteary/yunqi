package responses

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/types"
)

func TestNativeResponsesCompactFallsBackWhenUpstreamEndpointIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		drop   bool
		stream bool
	}{
		{"missing endpoint", false, false},
		{"transport interruption", true, false},
		{"streaming fallback", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var nativeCalls, fallbackCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/responses/compact":
					nativeCalls.Add(1)
					if tc.drop {
						panic(http.ErrAbortHandler)
					}
					http.Error(w, "native compaction is unavailable", http.StatusNotFound)
				case "/v1/responses":
					fallbackCalls.Add(1)
					writeNativeFallbackSummary(t, w, r, tc.stream)
				default:
					t.Errorf("unexpected compaction route: %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(upstream.Close)
			router, _ := newCompactTestRouter(t, []config.UpstreamConfig{{
				Name: "native-fallback", ServiceType: "responses", Status: "active", BaseURL: upstream.URL,
				APIKeys: []string{"test-compact-key"},
			}})
			request, err := json.Marshal(types.ResponsesRequest{
				Model: "fixture-model", Input: "Summarize the state.", PreviousResponseID: "resp_before", Stream: tc.stream,
			})
			if err != nil {
				t.Fatal(err)
			}
			result := performCompactRequest(t, router, string(request))
			if result.Code != http.StatusOK || nativeCalls.Load() == 0 || fallbackCalls.Load() != 1 {
				t.Fatalf("compaction = %d %s, native=%d fallback=%d", result.Code, result.Body.String(), nativeCalls.Load(), fallbackCalls.Load())
			}
			assertNativeFallbackSummary(t, result, tc.stream)
		})
	}
}

func writeNativeFallbackSummary(t *testing.T, w http.ResponseWriter, r *http.Request, stream bool) {
	t.Helper()
	var request types.ResponsesRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode fallback body: %v", err)
	}
	if r.Method != http.MethodPost || request.Stream != stream || request.PreviousResponseID != "" ||
		!strings.Contains(request.Instructions, "conversation compressor") {
		t.Errorf("fallback was not built as a local compaction request: method=%s payload=%+v", r.Method, request)
	}
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"type":"response.reasoning_summary_text.delta","delta":"hidden reasoning"}`+"\n\n"+
			"data: "+`{"type":"response.output_text.delta","delta":"Fallback summary"}`+"\n\n"+
			"data: "+`{"type":"response.completed","response":{"id":"resp_fallback"}}`+"\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"resp_fallback","output":[{"type":"reasoning","encrypted_content":"hidden reasoning"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Fallback summary"}]}]}`)
}

func assertNativeFallbackSummary(t *testing.T, result *httptest.ResponseRecorder, stream bool) {
	t.Helper()
	if stream {
		if result.Header().Get("Content-Type") != "text/event-stream" ||
			!strings.Contains(result.Body.String(), "Fallback summary") || !strings.Contains(result.Body.String(), "response.completed") ||
			strings.Contains(result.Body.String(), "hidden reasoning") {
			t.Fatalf("fallback stream = %v %s", result.Header(), result.Body.String())
		}
		return
	}
	var response types.ResponsesResponse
	if err := json.Unmarshal(result.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode fallback response: %v", err)
	}
	if response.ID != "resp_fallback" || response.PreviousID != "resp_before" || response.Status != "completed" {
		t.Fatalf("fallback response context = %+v", response)
	}
	if len(response.Output) != 1 || response.Output[0].Role != "assistant" || extractContentText(response.Output[0].Content) != "Fallback summary" {
		t.Fatalf("fallback output = %+v", response.Output)
	}
}
