package responses

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
)

const watchdogFirstDelta = `data: {"type":"response.output_text.delta","delta":"Here is the "}` + "\n\n"
const watchdogSecondDelta = `data: {"type":"response.output_text.delta","delta":"requested summary"}` + "\n\n"
const watchdogCompletion = `data: {"type":"response.completed","response":{"id":"resp_watchdog","usage":{"input_tokens":19,"output_tokens":3,"total_tokens":22}}}` + "\n\n"

func TestResponsesStreamIdleKeepaliveDoesNotReplaceCompletion(t *testing.T) {
	for _, drop := range []bool{false, true} {
		name := "client receives keepalive"
		if drop {
			name = "client disconnects on keepalive"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				recorder := &keepaliveFixtureWriter{ResponseRecorder: httptest.NewRecorder(), disconnect: drop}
				body, closeBody := timedResponsesPipe(watchdogFirstDelta, 16*time.Second, watchdogCompletion)
				defer closeBody()
				usage, err := runWatchdogFixture(recorder, body, common.StreamPreflightTimeouts{})
				if err != nil || usage == nil || usage.InputTokens != 19 || recorder.keepalives != 1 {
					t.Fatalf("idle stream result = %+v, %v, keepalives=%d", usage, err, recorder.keepalives)
				}
				wantCompletion := !drop
				if got := strings.Contains(recorder.Body.String(), "response.completed"); got != wantCompletion {
					t.Fatalf("stream completion delivered=%t, want %t: %s", got, wantCompletion, recorder.Body.String())
				}
			})
		})
	}
}

type keepaliveFixtureWriter struct {
	*httptest.ResponseRecorder
	disconnect bool
	keepalives int
}

func (w *keepaliveFixtureWriter) Write(data []byte) (int, error) {
	if string(data) == ": keepalive\n\n" {
		w.keepalives++
		if w.disconnect {
			return 0, syscall.EPIPE
		}
	}
	return w.ResponseRecorder.Write(data)
}

func TestResponsesStreamStallBeforeCommitLeavesResponseUnwritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, closeBody := timedResponsesPipe(strings.TrimSuffix(watchdogFirstDelta, "\n"), time.Second, watchdogCompletion)
		defer closeBody()
		recorder := httptest.NewRecorder()
		usage, err := runWatchdogFixture(recorder, body, common.StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: 30})
		if !errors.Is(err, common.ErrStreamStalled) || usage != nil || recorder.Flushed || recorder.Body.Len() != 0 {
			t.Fatalf("preflight stall committed a response: usage=%+v err=%v flushed=%t body=%q", usage, err, recorder.Flushed, recorder.Body.String())
		}
	})
}

func TestResponsesStreamToolIdleTimeoutBeatsGeneralTimeoutAfterCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tool := `data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_lookup","type":"function_call","call_id":"call_lookup","name":"lookup"}}` + "\n\n"
		body, closeBody := timedResponsesPipe(watchdogFirstDelta+watchdogSecondDelta+tool, time.Second, watchdogCompletion)
		defer closeBody()
		start := time.Now()
		recorder := httptest.NewRecorder()
		usage, err := runWatchdogFixture(recorder, body, common.StreamPreflightTimeouts{
			FirstContentTimeoutMs: 500, InactivityTimeoutMs: 2000, ToolCallIdleTimeoutMs: 40,
		})
		if !errors.Is(err, common.ErrStreamPostCommitStalled) || usage != nil || !recorder.Flushed {
			t.Fatalf("tool idle result = %+v, %v, flushed=%t body=%q", usage, err, recorder.Flushed, recorder.Body.String())
		}
		if elapsed := time.Since(start); elapsed >= time.Second || !strings.Contains(recorder.Body.String(), `"reason":"stream_stalled"`) {
			t.Fatalf("tool deadline or incomplete signal was lost: elapsed=%v body=%q", elapsed, recorder.Body.String())
		}
	})
}

func timedResponsesPipe(first string, delay time.Duration, terminal string) (io.ReadCloser, func()) {
	reader, writer := io.Pipe()
	stopped := make(chan struct{})
	go func() {
		defer func() { _ = writer.Close() }()
		if _, err := io.WriteString(writer, first); err != nil {
			return
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			_, _ = io.WriteString(writer, terminal)
		case <-stopped:
		}
	}()
	return reader, func() {
		close(stopped)
		_ = reader.Close()
	}
}

func runWatchdogFixture(w http.ResponseWriter, body io.ReadCloser, timeouts common.StreamPreflightTimeouts) (*types.Usage, error) {
	c, _ := httpbridge.TestContext(w)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
	return handleStreamSuccess(c, resp, "responses", &config.EnvConfig{}, nil, time.Now(),
		&types.ResponsesRequest{Model: "summary-model"}, []byte(`{"model":"summary-model","input":"Summarize decisions."}`), timeouts)
}

func TestResponsesStreamRepetitionGuardEndsWithIncompleteEvent(t *testing.T) {
	const phrase = "The summary repeats the same paragraph without advancing the answer. " +
		"Every sentence in the repeated paragraph is identical to the last one. "
	var stream strings.Builder
	stream.WriteString(watchdogFirstDelta)
	for index := range 40 {
		fmt.Fprintf(&stream, `data: {"type":"response.output_text.delta","delta":%q,"sequence_number":%d}`+"\n\n", phrase, index+1)
	}
	stream.WriteString(watchdogCompletion)
	recorder := httptest.NewRecorder()
	usage, err := runWatchdogFixture(recorder, io.NopCloser(strings.NewReader(stream.String())), common.StreamPreflightTimeouts{})
	if !errors.Is(err, common.ErrStreamRepetitionLoop) || usage != nil || !recorder.Flushed {
		t.Fatalf("repeating stream = %+v, %v, flushed=%t", usage, err, recorder.Flushed)
	}
	output := recorder.Body.String()
	if !strings.Contains(output, `"reason":"repetition_loop"`) || strings.Contains(output, "response.completed") {
		t.Fatalf("repeating stream did not terminate with an incomplete event: %q", output)
	}
}
