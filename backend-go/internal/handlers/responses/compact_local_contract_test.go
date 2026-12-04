package responses

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
)

func TestLocalCompactV2StreamsOneCompactionItemAndRetainsUsage(t *testing.T) {
	const upstream = `data: {"type":"response.reasoning_summary_text.delta","delta":"hidden reasoning"}

data: {"type":"response.output_text.delta","delta":"Keep the "}

data: {"type":"response.output_text.delta","delta":"last decision"}

data: {"type":"response.completed","response":{"id":"resp_upstream","usage":{"input_tokens":18,"output_tokens":5,"total_tokens":23}}}

`
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	req := types.ResponsesRequest{Model: "summary-model", PreviousResponseID: "resp_previous"}
	recorder, succeeded, failed := runLocalCompactV2Handler(t, strings.NewReader(upstream), true, "responses", req, manager)
	if !succeeded || failed != nil || recorder.Code != http.StatusOK {
		t.Fatalf("compact execution = %t, %+v, status %d", succeeded, failed, recorder.Code)
	}
	if recorder.Header().Get("Content-Type") != "text/event-stream" || recorder.Header().Get("X-Accel-Buffering") != "no" {
		t.Errorf("stream headers = %v", recorder.Header())
	}
	got := decodeLocalCompactionStream(t, recorder.Body.String())
	assertLocalCompactionItem(t, got, "Keep the last decision")
	if got.ID != "resp_upstream" || got.Model != req.Model || got.PreviousID != req.PreviousResponseID {
		t.Errorf("compaction identity was lost: %+v", got)
	}
	if got.Usage.InputTokens != 18 || got.Usage.OutputTokens != 5 || got.Usage.TotalTokens != 23 {
		t.Errorf("completed response usage = %+v", got.Usage)
	}
	assertLocalCompactSession(t, manager, got.ID, "Keep the last decision")
}

func TestLocalCompactV2StreamEstimatesUsageForUnmeteredSummary(t *testing.T) {
	const upstream = `data: {"type":"response.output_text.delta","delta":"The chosen design uses bounded retries."}

`
	req := types.ResponsesRequest{
		Model: "summary-model",
		Input: []types.ResponsesItem{{Type: "message", Role: "user", Content: "Summarize the design."}},
	}
	recorder, succeeded, failed := runLocalCompactV2Handler(t, strings.NewReader(upstream), true, "responses", req, nil)
	if !succeeded || failed != nil {
		t.Fatalf("compact execution = %t, %+v", succeeded, failed)
	}
	got := decodeLocalCompactionStream(t, recorder.Body.String())
	assertLocalCompactionItem(t, got, "The chosen design uses bounded retries.")
	if !strings.HasPrefix(got.ID, "resp_") || got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0 ||
		got.Usage.TotalTokens != got.Usage.InputTokens+got.Usage.OutputTokens {
		t.Fatalf("local ID or estimated token counts missing: %+v", got)
	}
}

func TestLocalCompactV2UpstreamFailuresRemainRetryableBeforeCommit(t *testing.T) {
	readError := errors.New("upstream stream ended unexpectedly")
	for _, tc := range []struct {
		name   string
		body   io.Reader
		stream bool
		cause  error
	}{
		{"stream read error", iotest.ErrReader(readError), true, readError},
		{"stream missing summary", strings.NewReader("event: ping\n\n"), true, nil},
		{"malformed JSON", strings.NewReader("{"), false, nil},
		{"JSON missing summary", strings.NewReader(`{"id":"resp_no_summary","output":[]}`), false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder, succeeded, failed := runLocalCompactV2Handler(t, tc.body, tc.stream, "responses", types.ResponsesRequest{Model: "summary-model"}, nil)
			if succeeded || failed == nil || failed.status != http.StatusBadGateway || !failed.shouldFailover {
				t.Fatalf("compact execution = %t, %+v, want retryable 502", succeeded, failed)
			}
			if tc.cause != nil && !errors.Is(failed.err, tc.cause) {
				t.Errorf("upstream error = %v, want %v", failed.err, tc.cause)
			}
			if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") == "text/event-stream" {
				t.Errorf("failed compaction committed a stream or response: %v, %q", recorder.Header(), recorder.Body.String())
			}
		})
	}
}

func TestLocalCompactV2NonStreamPreservesMetadataAndStorePreference(t *testing.T) {
	const upstream = `{"output":[{"type":"reasoning","encrypted_content":"hidden"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Selected summary"}]}],"usage":{"input_tokens":30,"output_tokens":6,"total_tokens":36}}`
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	store := false
	req := types.ResponsesRequest{Model: "summary-model", PreviousResponseID: "resp_previous", Store: &store}
	recorder, succeeded, failed := runLocalCompactV2Handler(t, strings.NewReader(upstream), false, "responses", req, manager)
	if !succeeded || failed != nil || recorder.Code != http.StatusOK {
		t.Fatalf("compact execution = %t, %+v, status %d", succeeded, failed, recorder.Code)
	}
	var got types.ResponsesResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("read compaction JSON: %v", err)
	}
	assertLocalCompactionItem(t, got, "Selected summary")
	if got.Model != req.Model || got.PreviousID != req.PreviousResponseID || !strings.HasPrefix(got.ID, "resp_") || got.Status != "completed" {
		t.Errorf("compaction metadata = %+v", got)
	}
	if recorder.Header().Get("X-Request-Id") != "cmp-upstream" {
		t.Errorf("upstream request ID header = %v", recorder.Header())
	}
	if _, err := manager.GetSessionByResponseID(got.ID); err == nil {
		t.Fatalf("store=false persisted response %s", got.ID)
	}
}

func runLocalCompactV2Handler(t *testing.T, body io.Reader, stream bool, provider string, req types.ResponsesRequest, manager *session.SessionManager) (*httptest.ResponseRecorder, bool, *compactError) {
	t.Helper()
	return runLocalCompactFixture(t, body, func(c fiber.Ctx, resp *http.Response) (bool, *compactError) {
		if stream {
			return handleLocalCompactV2Stream(c, resp, provider, req, manager)
		}
		return handleLocalCompactV2NonStream(c, resp, provider, req, manager)
	})
}

func runLocalCompactFixture(t *testing.T, body io.Reader, run func(fiber.Ctx, *http.Response) (bool, *compactError)) (*httptest.ResponseRecorder, bool, *compactError) {
	t.Helper()
	var succeeded bool
	var failed *compactError
	app := httpbridge.NewApp()
	app.Post("/v1/responses/compact", func(c fiber.Ctx) error {
		resp := &http.Response{
			Header: http.Header{"X-Request-Id": {"cmp-upstream"}},
			Body:   io.NopCloser(body),
		}
		succeeded, failed = run(c, resp)
		return nil
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
	httpbridge.Handler(app).ServeHTTP(recorder, request)
	return recorder, succeeded, failed
}

func decodeLocalCompactionStream(t *testing.T, stream string) types.ResponsesResponse {
	t.Helper()
	events := strings.Split(strings.TrimSpace(stream), "\n\n")
	if len(events) != 2 || !strings.HasPrefix(events[0], "event: response.output_item.done\ndata: ") ||
		!strings.HasPrefix(events[1], "event: response.completed\ndata: ") {
		t.Fatalf("expected an item event followed by completion, got %q", stream)
	}
	var completed struct {
		Response types.ResponsesResponse `json:"response"`
	}
	_, data, _ := strings.Cut(events[1], "\ndata: ")
	if err := json.Unmarshal([]byte(data), &completed); err != nil {
		t.Fatalf("invalid completion event %q: %v", data, err)
	}
	return completed.Response
}

func assertLocalCompactionItem(t *testing.T, response types.ResponsesResponse, summary string) {
	t.Helper()
	if len(response.Output) != 1 || response.Output[0].Type != "compaction" || response.Output[0].EncryptedContent != summary {
		t.Fatalf("compaction output = %+v, want one compaction item with %q", response.Output, summary)
	}
}

func assertLocalCompactSession(t *testing.T, manager *session.SessionManager, responseID, summary string) {
	t.Helper()
	stored, err := manager.GetSessionByResponseID(responseID)
	if err != nil {
		t.Fatalf("load stored session for response %s: %v", responseID, err)
	}
	if len(stored.Messages) != 2 || stored.Messages[1].Role != "assistant" || stored.Messages[1].Content != summary {
		t.Fatalf("compacted session = %+v", stored.Messages)
	}
}

func TestLegacyLocalCompactStreamFiltersReasoningAndStoresTranscript(t *testing.T) {
	const upstream = `data: {"type":"response.reasoning_text.delta","delta":"unpublished reasoning"}

data: {"type":"response.output_text.delta","delta":"handover text"}

data: {"type":"response.completed","response":{"id":"resp_legacy"}}

`
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	req := types.ResponsesRequest{Model: "summary-model", PreviousResponseID: "resp_previous"}
	recorder, succeeded, failed := runLocalCompactFixture(t, strings.NewReader(upstream), func(c fiber.Ctx, resp *http.Response) (bool, *compactError) {
		return handleLocalCompactStream(c, resp, "responses", req, manager)
	})
	if !succeeded || failed != nil || recorder.Code != http.StatusOK || !recorder.Flushed {
		t.Fatalf("legacy compact execution = %t, %+v, status=%d, flushed=%t", succeeded, failed, recorder.Code, recorder.Flushed)
	}
	if got := recorder.Body.String(); !strings.Contains(got, "handover text") || !strings.Contains(got, "resp_legacy") ||
		strings.Contains(got, "unpublished reasoning") {
		t.Fatalf("legacy stream events = %q", got)
	}
	assertLocalCompactSession(t, manager, "resp_legacy", "handover text")
}

type compactFixtureTemplate func(taskClass, domain, transcript string) string

func (f compactFixtureTemplate) FindBestPrompt(taskClass, domain, transcript string) string {
	return f(taskClass, domain, transcript)
}

func TestLocalCompactionRequestUsesHistoryTemplateAndUpstreamModel(t *testing.T) {
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	manager.CreateCompactedSession("resp_history", []types.ResponsesItem{
		{Type: "message", Role: "assistant", Content: "Review kept the original timeout"},
	}, 10)
	template := compactFixtureTemplate(func(class, domain, transcript string) string {
		assertHistoryCompactionClassification(t, class, domain, transcript)
		return "Write a concise review handover."
	})
	const request = `{"model":"conversation-model","previous_response_id":"resp_history","instructions":"Code review","input":"Confirm the retry limit","max_output_tokens":1024,"temperature":0.4,"top_p":0.9,"user":"fixture-user"}`
	data, err := buildLocalCompactRequestBody([]byte(request), true, manager, &config.UpstreamConfig{CompactModel: "compaction-model"}, template)
	if err != nil {
		t.Fatal(err)
	}
	var options types.ResponsesRequest
	if err := json.Unmarshal(data, &options); err != nil {
		t.Fatalf("decode compact request: %v", err)
	}
	if options.Model != "compaction-model" || options.Instructions != "Write a concise review handover." || options.MaxTokens != 1024 ||
		!options.Stream || options.Temperature != 0.4 || options.TopP != 0.9 || options.User != "fixture-user" {
		t.Fatalf("backend compaction options = %+v", options)
	}
}

func assertHistoryCompactionClassification(t *testing.T, class, domain, transcript string) {
	t.Helper()
	if class != "lightweight" || domain != "code_review" {
		t.Errorf("template lookup = (%q, %q), want lightweight code review", class, domain)
	}
	historical := strings.Index(transcript, "Review kept the original timeout")
	current := strings.Index(transcript, "Confirm the retry limit")
	if historical < 0 || current <= historical {
		t.Errorf("session history and current input were not ordered correctly: %s", transcript)
	}
}

func TestLocalCompactionRequiresValidConversationContext(t *testing.T) {
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	for _, tc := range []struct{ name, body, explanation string }{
		{"invalid JSON", "{", "解析 compact 请求失败"},
		{"no history or input", `{"model":"summary-model"}`, "input 为空"},
		{"missing continuation", `{"model":"summary-model","previous_response_id":"resp_missing"}`, "previous_response_id 未命中"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildLocalCompactRequestBody([]byte(tc.body), false, manager, nil, nil)
			if got != nil || err == nil || !strings.Contains(err.Error(), tc.explanation) {
				t.Fatalf("invalid compact request returned %q, %v", got, err)
			}
		})
	}
}
