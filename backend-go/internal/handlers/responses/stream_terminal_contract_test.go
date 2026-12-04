package responses

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
)

const terminalContractStream = "event:response.output_text.delta\n" +
	`data:{"type":"response.output_text.delta","delta":"decisions recorded"}` + "\n\n" +
	"event:response.completed\n" +
	`data:{"type":"response.completed","response":{"id":"resp_terminal","model":"provider-name","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"decisions recorded"}]}],"usage":{"input_tokens":20,"output_tokens":4,"total_tokens":24}}}` + "\n\n"

func TestNativeResponsesStreamRewritesCompletedModelForClientOnly(t *testing.T) {
	recorder := httptest.NewRecorder()
	usage, err := runTerminalStreamFixture(recorder, terminalContractStream, http.Header{}, &config.EnvConfig{
		RewriteResponseModel: true,
		EnableResponseLogs:   true,
		LogLevel:             "debug",
	}, nil)
	if err != nil || recorder.Code != http.StatusOK || !recorder.Flushed || usage == nil {
		t.Fatalf("stream = status %d, flushed=%t, usage=%+v, err=%v", recorder.Code, recorder.Flushed, usage, err)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "event: response.output_text.delta") || !strings.Contains(body, "decisions recorded") ||
		!strings.Contains(body, `"model":"client-alias"`) || strings.Contains(body, "provider-name") {
		t.Fatalf("model rewrite or SSE field normalization lost stream content: %s", body)
	}
	if usage.InputTokens != 20 || usage.OutputTokens != 4 {
		t.Fatalf("provider token counts changed during model rewrite: %+v", usage)
	}
}

type disconnectedResponsesWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *disconnectedResponsesWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, syscall.EPIPE
}

func TestResponsesStreamPersistsCompletedSessionAfterClientDisconnects(t *testing.T) {
	writer := &disconnectedResponsesWriter{ResponseRecorder: httptest.NewRecorder()}
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	usage, err := runTerminalStreamFixture(writer, terminalContractStream, http.Header{}, &config.EnvConfig{LogLevel: "info"}, manager)
	if err != nil || writer.writes == 0 || usage == nil || usage.InputTokens != 20 {
		t.Fatalf("stream after disconnect = %+v, %v, writes=%d", usage, err, writer.writes)
	}
	stored, err := manager.GetSessionByResponseID("resp_terminal")
	if err != nil {
		t.Fatalf("successful upstream completion was not persisted: %v", err)
	}
	if len(stored.Messages) < 2 {
		t.Fatalf("incomplete session after disconnect: %+v", stored.Messages)
	}
	last := stored.Messages[len(stored.Messages)-1]
	if last.Role != "assistant" || !strings.Contains(extractContentText(last.Content), "decisions recorded") {
		t.Fatalf("final session message was not retained: %+v", last)
	}
}

func TestResponsesStreamRejectsInvalidGzipBeforeWritingHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	headers := http.Header{"Content-Encoding": {"gzip"}}
	usage, err := runTerminalStreamFixture(recorder, "invalid gzip body", headers, &config.EnvConfig{}, nil)
	if !errors.Is(err, common.ErrInvalidResponseBody) || usage != nil {
		t.Fatalf("invalid upstream encoding = %+v, %v", usage, err)
	}
	if recorder.Flushed || recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") == "text/event-stream" {
		t.Fatalf("invalid upstream encoding committed an SSE stream: %v", recorder.Header())
	}
}

func runTerminalStreamFixture(w http.ResponseWriter, body string, headers http.Header, cfg *config.EnvConfig, manager *session.SessionManager) (*types.Usage, error) {
	c, _ := httpbridge.TestContext(w)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	headers.Set("Content-Type", "text/event-stream")
	resp := &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(strings.NewReader(body))}
	return handleStreamSuccess(c, resp, "responses", cfg, manager, time.Now(),
		&types.ResponsesRequest{Model: "client-alias", Input: "What was decided?"},
		[]byte(`{"model":"client-alias","input":"What was decided?"}`), common.StreamPreflightTimeouts{})
}

func TestResponsesStreamTextExtractsNestedContentAndSeparatesReasoning(t *testing.T) {
	const event = "data: not JSON\n" +
		`data:{"type":"response.output_json.delta","delta":"JSON "}` + "\n" +
		`data: {"type":"response.audio_transcript.done","transcript":"audio "}` + "\n" +
		`data: {"type":"response.content_part.done","part":{"type":"reasoning_text","text":"internal "}}` + "\n" +
		`data: {"type":"response.completed","response":{"output":[false,{"type":"message","content":[null,{"content":{"content":"nested "}}]},{"type":"refusal","refusal":"refusal"}]}}` + "\n"
	var all, deliverable bytes.Buffer
	extractResponsesTextFromEvent(event, &all)
	extractResponsesDeliverableTextFromEvent(event, &deliverable)
	if got := all.String(); got != "JSON audio internal nested refusal" {
		t.Errorf("stream text = %q", got)
	}
	if got := deliverable.String(); got != "JSON audio nested refusal" {
		t.Errorf("deliverable text = %q", got)
	}
}
