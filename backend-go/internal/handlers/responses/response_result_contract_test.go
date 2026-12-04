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

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/soulteary/yunqi/internal/types"
)

func TestResponsesNonStreamMalformedAndEmptyOutputAllowFailoverBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"non-JSON payload", "<html>" + strings.Repeat("failed-upstream ", 20) + "</html>", common.ErrInvalidResponseBody},
		{"empty output", `{"id":"resp_empty","status":"completed","output":[]}`, common.ErrEmptyNonStreamResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder, usage, err := runNonStreamResultFixture(strings.NewReader(tc.body))
			if !errors.Is(err, tc.want) || usage != nil || recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
				t.Fatalf("non-stream result committed before failover: err=%v usage=%+v headers=%v body=%q", err, usage, recorder.Header(), recorder.Body.String())
			}
		})
	}
}

func TestResponsesNonStreamReadFailureReturnsAnHTTPError(t *testing.T) {
	readFailure := errors.New("upstream reader stopped")
	recorder, usage, err := runNonStreamResultFixture(iotest.ErrReader(readFailure))
	if !errors.Is(err, readFailure) || usage != nil || recorder.Code != http.StatusInternalServerError ||
		!strings.Contains(recorder.Body.String(), "Failed to read response") {
		t.Fatalf("upstream read failure = %v, usage=%+v, response=%d %s", err, usage, recorder.Code, recorder.Body.String())
	}
}

func TestResponsesNonStreamEstimatesMissingUsageAndReturnsRequestedAlias(t *testing.T) {
	const body = `{"id":"resp_summary","model":"provider-model","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The plan prioritizes exact results and stable inputs."}]}],"status":"completed"}`
	recorder, usage, err := runNonStreamResultFixture(strings.NewReader(body))
	if err != nil || recorder.Code != http.StatusOK || usage == nil {
		t.Fatalf("non-stream estimate = %+v, %v, status=%d", usage, err, recorder.Code)
	}
	var response types.ResponsesResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode estimated response: %v", err)
	}
	if response.ID != "resp_summary" || response.Model != "client-model" || len(response.Output) != 1 {
		t.Fatalf("response identity or content was lost: %+v", response)
	}
	if usage.InputTokens <= 0 || usage.OutputTokens <= 0 || response.Usage.InputTokens != usage.InputTokens ||
		response.Usage.OutputTokens != usage.OutputTokens || response.Usage.TotalTokens != usage.InputTokens+usage.OutputTokens {
		t.Fatalf("client usage and internal metrics differ: client=%+v metrics=%+v", response.Usage, usage)
	}
}

func runNonStreamResultFixture(body io.Reader) (*httptest.ResponseRecorder, *types.Usage, error) {
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	const payload = `{"model":"client-model","input":"Report the state of the project.","store":false}`
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload)))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(body)}
	store := false
	req := &types.ResponsesRequest{Model: "client-model", Input: "Report the state of the project.", Store: &store}
	usage, err := handleSuccess(c, resp, &providers.ResponsesProvider{}, nil, "", "responses",
		&config.EnvConfig{RewriteResponseModel: true, EnableResponseLogs: true}, nil, time.Now(), req, []byte(payload), common.StreamPreflightTimeouts{})
	return recorder, usage, err
}
