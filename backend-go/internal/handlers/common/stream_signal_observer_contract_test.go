package common

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSharedStreamObservationDistinguishesTextFromToolEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		text   []string
		marked bool
	}{
		{name: "ordinary text", text: []string{"fixture ", "response"}},
		{name: "markers span content events", text: []string{"<sev", "erity>low</severity> <tool_", "call>example</tool_call>"}, marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			started := time.Now()
			StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture", "request", started)
			observer := GetStreamTimeoutObserver(c)
			require.NotNil(t, observer)
			assert.False(t, observer.SawSeverityTag())
			assert.False(t, observer.SawPseudoToolCallMarker())
			events := make(chan string, len(tc.text)+1)
			for _, text := range tc.text {
				events <- observerFixtureTextEvent(text)
			}
			events <- "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
			close(events)

			env := &config.EnvConfig{}
			stream := NewStreamContext(env)
			_, err := ProcessStreamEvents(c, httpbridge.Writer(c), recorder, events, nil, stream, env, started, nil, StreamPreflightTimeouts{})
			require.NoError(t, err)
			assert.Equal(t, strings.Join(tc.text, ""), stream.OutputTextBuffer.String())
			assert.Equal(t, tc.marked, observer.SawSeverityTag())
			assert.Equal(t, tc.marked, observer.SawPseudoToolCallMarker())
			assert.False(t, observer.SawToolCall())
			assert.False(t, observer.SawRepetitionLoop())
		})
	}
}

func TestSharedStreamStopsOnRepeatedProviderText(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	started := time.Now()
	StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture", "request", started)
	observer := GetStreamTimeoutObserver(c)
	require.NotNil(t, observer)

	events := make(chan string, 2)
	events <- observerFixtureTextEvent(strings.Repeat(repetitionLoopSamplePhrase, 42))
	events <- observerFixtureTextEvent("fixture tail should be skipped")
	close(events)

	env := &config.EnvConfig{}
	usage, err := ProcessStreamEvents(c, httpbridge.Writer(c), recorder, events, nil, NewStreamContext(env), env, started, nil, StreamPreflightTimeouts{})
	require.ErrorIs(t, err, ErrStreamRepetitionLoop)
	assert.Nil(t, usage)
	assert.True(t, observer.SawRepetitionLoop())
	assert.Contains(t, recorder.Body.String(), "event: error")
	assert.NotContains(t, recorder.Body.String(), "fixture tail should be skipped")
}

func observerFixtureTextEvent(text string) string {
	return fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", text)
}
