package responses

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFoldEmitterUsageOnlyCompletionRequiresCompaction(t *testing.T) {
	for _, compaction := range []bool{false, true} {
		name := "normal turn"
		if compaction {
			name = "compaction"
		}
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			req := &types.ResponsesRequest{Model: "fixture-model"}
			if compaction {
				req.Input = []interface{}{map[string]interface{}{"type": "compaction_trigger"}}
			}
			emitter := newResponsesFoldHTTPEmitter(c, responsesFoldTestResp(""), nil, req)
			event := map[string]interface{}{
				"type": "response.completed", "response": map[string]interface{}{"id": "resp_fixture", "output": []interface{}{},
					"usage": map[string]interface{}{"input_tokens": 4, "output_tokens": 2}},
			}
			err := emitter.emit(event)
			if compaction {
				require.NoError(t, err)
				assert.True(t, emitter.committed)
				assert.Contains(t, recorder.Body.String(), "event: response.completed")
				return
			}
			require.ErrorIs(t, err, common.ErrEmptyStreamResponse)
			assert.False(t, emitter.committed)
			assert.Empty(t, recorder.Body.String())
		})
	}
}

func TestFoldEmitterReportsProviderErrorsBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		name, errorType, code, message string
		wantBlacklist                  bool
	}{
		{name: "authentication rejection", errorType: "authentication_error", code: "invalid_api_key", message: "Invalid API key", wantBlacklist: true},
		{name: "unusual provider rejection", errorType: "fixture_provider_error", code: "fixture-code", message: "fixture failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			emitter := newResponsesFoldHTTPEmitter(c, responsesFoldTestResp(""), nil, &types.ResponsesRequest{})
			err := emitter.emit(map[string]interface{}{
				"type": "response.failed", "response": map[string]interface{}{
					"error": map[string]interface{}{"type": tc.errorType, "code": tc.code, "message": tc.message},
				},
			})
			if tc.wantBlacklist {
				var blocked *common.ErrBlacklistKey
				require.ErrorAs(t, err, &blocked)
				assert.NotEmpty(t, blocked.Reason)
			} else {
				require.ErrorIs(t, err, common.ErrEmptyStreamResponse)
				assert.ErrorContains(t, err, tc.message)
			}
			assert.False(t, emitter.committed)
			assert.Empty(t, recorder.Body.String())
		})
	}
}

func TestFoldEmitterCommitsToolAndRecordsCompletedSession(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	common.StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture-channel", "fixture-request", time.Now())
	manager := session.NewSessionManager(time.Hour, 100, 100000)
	emitter := newResponsesFoldHTTPEmitter(c, responsesFoldTestResp(""), manager, &types.ResponsesRequest{Input: "fixture question"})
	require.NoError(t, emitter.emit(map[string]interface{}{
		"type": "response.output_item.done",
		"item": map[string]interface{}{"type": "function_call", "name": "fixture_lookup", "call_id": "call_fixture", "arguments": "{}"},
	}))
	require.NoError(t, emitter.emit(map[string]interface{}{
		"type": "response.completed", "response": map[string]interface{}{"id": "resp_fixture", "status": "completed"},
	}))
	emitter.finish()
	assert.True(t, emitter.committed)
	assert.True(t, common.GetStreamTimeoutObserver(c).SawToolCall())
	assert.Contains(t, recorder.Body.String(), "call_fixture")
	state, err := manager.GetSessionByResponseID("resp_fixture")
	require.NoError(t, err)
	require.Len(t, state.Messages, 2)
	assert.Equal(t, "call_fixture", state.Messages[1].CallID)
}

func TestFoldEmitterReturnsClientWriteFailure(t *testing.T) {
	recorder := &badFoldResponseWriter{ResponseRecorder: httptest.NewRecorder()}
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	emitter := newResponsesFoldHTTPEmitter(c, responsesFoldTestResp(""), nil, &types.ResponsesRequest{})
	require.NoError(t, emitter.emit(map[string]interface{}{"type": "response.created"}))
	err := emitter.emit(map[string]interface{}{"type": "response.output_text.delta", "delta": "fixture output"})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	assert.Empty(t, recorder.Body.String())
}

type badFoldResponseWriter struct {
	*httptest.ResponseRecorder
}

func (*badFoldResponseWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}
