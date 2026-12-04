package common

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesStreamSetupErrorClosesBodyAndWritesJSON(t *testing.T) {
	providerErr := errors.New("fixture provider cannot initialize stream")
	source := &messagesStreamFixtureBody{Reader: strings.NewReader("")}
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	usage, err := HandleStreamResponse(c, &http.Response{Body: source}, messagesStreamFixtureProvider{setupErr: providerErr},
		&config.EnvConfig{}, time.Now(), &config.UpstreamConfig{}, nil, "fixture-model", StreamPreflightTimeouts{})
	require.ErrorIs(t, err, providerErr)
	assert.Nil(t, usage)
	assert.True(t, source.closed)
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.JSONEq(t, `{"error":"Failed to handle stream response"}`, recorder.Body.String())
}

func TestMessagesStreamPreflightTimeoutDoesNotCommitResponse(t *testing.T) {
	const firstContent = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"fixture\"}}\n\n"
	for _, tc := range []struct {
		name, initial string
		want          error
	}{
		{name: "no first content", want: ErrStreamFirstContentTimeout},
		{name: "idle after first content", initial: firstContent, want: ErrStreamStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := &messagesStreamFixtureBody{Reader: strings.NewReader("")}
				events := make(chan string, 1)
				errs := make(chan error)
				defer close(events)
				defer close(errs)
				if tc.initial != "" {
					events <- tc.initial
				}
				provider := messagesStreamFixtureProvider{events: events, errs: errs}
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
				usage, err := HandleStreamResponse(c, &http.Response{Body: source}, provider, &config.EnvConfig{}, time.Now(),
					&config.UpstreamConfig{}, nil, "fixture-model", StreamPreflightTimeouts{FirstContentTimeoutMs: 100, InactivityTimeoutMs: 100})
				require.ErrorIs(t, err, tc.want)
				assert.Nil(t, usage)
				assert.True(t, source.closed)
				assert.False(t, httpbridge.Writer(c).Written())
				assert.Empty(t, recorder.Body.String())
			})
		})
	}
}

func TestSupersededMessagesStreamClosesBodyBeforeCommit(t *testing.T) {
	source := &messagesStreamFixtureBody{Reader: strings.NewReader("")}
	events := make(chan string, 1)
	events <- terminalGuardPrefixes["messages"]
	close(events)
	errs := make(chan error)
	close(errs)
	provider := messagesStreamFixtureProvider{events: events, errs: errs}
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	gate := racing.NewGate()
	require.True(t, gate.ClaimBy(1))
	setBranchContext(c, gate, racing.RoleShadow, 2)
	usage, err := HandleStreamResponse(c, &http.Response{Body: source}, provider, &config.EnvConfig{}, time.Now(),
		&config.UpstreamConfig{}, nil, "fixture-model", StreamPreflightTimeouts{})
	require.ErrorIs(t, err, ErrRacingSuperseded)
	assert.Nil(t, usage)
	assert.True(t, source.closed)
	assert.False(t, httpbridge.Writer(c).Written())
	assert.Empty(t, recorder.Body.String())
}

type messagesStreamFixtureProvider struct {
	providers.Provider
	events   <-chan string
	errs     <-chan error
	setupErr error
}

func (p messagesStreamFixtureProvider) HandleStreamResponse(io.ReadCloser) (<-chan string, <-chan error, error) {
	return p.events, p.errs, p.setupErr
}

type messagesStreamFixtureBody struct {
	io.Reader
	closed bool
}

func (b *messagesStreamFixtureBody) Close() error {
	b.closed = true
	return nil
}
