package responses

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesPreflightRejectsMalformedToolsAndUnrecognizedOnlyEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
	}{
		{name: "malformed completed arguments", events: []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"fixture_lookup","call_id":"call_fixture"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"fixture_lookup","call_id":"call_fixture","arguments":"{"}}`,
		}},
		{name: "unknown metadata only", events: []string{
			`{"type":"response.created","response":{"id":"resp_probe"}}`,
			`{"type":"response.provider_fixture_metadata","detail":"fixture metadata"}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream strings.Builder
			for _, event := range tc.events {
				stream.WriteString("data: " + event + "\n\n")
			}
			recorder := httptest.NewRecorder()
			usage, err := runWatchdogFixture(recorder, io.NopCloser(strings.NewReader(stream.String())), common.StreamPreflightTimeouts{})
			require.ErrorIs(t, err, common.ErrEmptyStreamResponse)
			assert.Nil(t, usage)
			assert.Empty(t, recorder.Body.String())
			assert.Empty(t, recorder.Header().Get("Content-Type"))
			assert.False(t, recorder.Flushed)
		})
	}
}

func TestResponsesPreflightKeepaliveDoesNotCountAsFirstContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, stop := timedResponsesPipe(": fixture keepalive\n\n", time.Second, watchdogCompletion)
		defer stop()
		recorder := httptest.NewRecorder()
		usage, err := runWatchdogFixture(recorder, body, common.StreamPreflightTimeouts{FirstContentTimeoutMs: 30})
		require.ErrorIs(t, err, common.ErrStreamFirstContentTimeout)
		assert.Nil(t, usage)
		assert.Empty(t, recorder.Body.String())
		assert.False(t, recorder.Flushed)
	})
}

func TestResponsesInterruptedRepetitionKeepsResumeState(t *testing.T) {
	const responseID = "resp_repetition_fixture"
	const reasoningID = "rs_repetition_fixture"
	const phrase = "The fixture repeats a sentence with the same text seen in its previous response. " +
		"The stream should terminate once repeated content has met the configured threshold. "
	events := []string{
		`{"type":"response.created","response":{"id":"` + responseID + `","status":"in_progress"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"` + reasoningID + `"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"` + reasoningID + `","encrypted_content":"fixture-opaque-reasoning","summary":[]}}`,
	}
	var stream strings.Builder
	for _, event := range events {
		stream.WriteString("data: " + event + "\n\n")
	}
	stream.WriteString(watchdogFirstDelta)
	for i := range 40 {
		fmt.Fprintf(&stream, `data: {"type":"response.output_text.delta","delta":%q,"sequence_number":%d}`+"\n\n", phrase, i+10)
	}
	stream.WriteString(watchdogCompletion)
	const previousResponseID = "resp_previous_fixture"
	const body = `{"model":"fixture-model","input":"Summarize the fixture.","stream":true,"previous_response_id":"` + previousResponseID + `"}`
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)))
	manager := session.NewSessionManager(time.Hour, 100, 100000)
	previous, err := manager.GetOrCreateSession("")
	require.NoError(t, err)
	manager.RecordResponseMapping(previousResponseID, previous.ID)
	req := &types.ResponsesRequest{Model: "fixture-model", Input: "Summarize the fixture.", Stream: true, PreviousResponseID: previousResponseID}
	usage, err := handleStreamSuccess(c, responsesFoldTestResp(stream.String()), "responses", &config.EnvConfig{}, manager,
		time.Now(), req, []byte(body), common.StreamPreflightTimeouts{})
	require.ErrorIs(t, err, common.ErrStreamRepetitionLoop)
	assert.Nil(t, usage)
	assert.Contains(t, recorder.Body.String(), `"reason":"repetition_loop"`)
	assert.NotContains(t, recorder.Body.String(), "event: response.completed")
	resume, err := manager.GetSession(previous.ID)
	require.NoError(t, err)
	require.Len(t, resume.Messages, 2)
	assert.Equal(t, reasoningID, resume.Messages[1].ID)
	assert.Equal(t, "fixture-opaque-reasoning", resume.Messages[1].EncryptedContent)
}
