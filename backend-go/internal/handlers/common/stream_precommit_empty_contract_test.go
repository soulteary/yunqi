package common

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestMessagesStreamEmptyAndRejectedProviderFramesLeaveClientUncommitted(t *testing.T) {
	t.Run("usage without content", func(t *testing.T) {
		err := runUncommittedMessagesFixture(t,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":8}}}`,
			`data: {"type":"message_stop"}`,
		)
		require.ErrorIs(t, err, ErrEmptyStreamResponse)
	})
	t.Run("provider credential rejection", func(t *testing.T) {
		err := runUncommittedMessagesFixture(t, `data: {"type":"error","error":{"type":"authentication_error","message":"invalid fixture credential"}}`)
		var rejected *ErrBlacklistKey
		require.ErrorAs(t, err, &rejected)
		require.Equal(t, "authentication_error", rejected.Reason)
		require.Contains(t, rejected.Message, "invalid fixture credential")
	})
}

func runUncommittedMessagesFixture(t *testing.T, frames ...string) error {
	t.Helper()
	events := make(chan string, len(frames))
	for _, frame := range frames {
		events <- frame
	}
	close(events)
	errs := make(chan error)
	close(errs)
	provider := messagesStreamFixtureProvider{events: events, errs: errs}
	source := &messagesStreamFixtureBody{Reader: strings.NewReader("")}
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	usage, err := HandleStreamResponse(ctx, &http.Response{Body: source}, provider, &config.EnvConfig{}, time.Now(),
		&config.UpstreamConfig{}, nil, "fixture-model", StreamPreflightTimeouts{})
	require.Nil(t, usage)
	require.True(t, source.closed)
	require.False(t, httpbridge.Writer(ctx).Written())
	require.Empty(t, recorder.Body.String())
	return err
}
