package common

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUsageDrainWriterOnlyForwardsWhileClientConnected(t *testing.T) {
	for _, tc := range []struct {
		name         string
		disconnected bool
	}{
		{name: "connected"},
		{name: "disconnected", disconnected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if tc.disconnected {
				cancel()
			}
			record := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(record)
			original := httpbridge.Writer(c)
			writer := &usageDrainWriter{ResponseWriter: original, client: client}
			assert.Same(t, original, writer.Unwrap())
			writer.WriteHeader(http.StatusAccepted)
			writer.WriteHeaderNow()
			writer.Flush()
			n, err := writer.WriteString("fixture stream event")
			if tc.disconnected {
				require.ErrorIs(t, err, context.Canceled)
				assert.Zero(t, n)
				assert.False(t, original.Written())
				assert.False(t, record.Flushed)
				assert.Empty(t, record.Body.String())
				return
			}
			require.NoError(t, err)
			assert.Positive(t, n)
			assert.True(t, original.Written())
			assert.True(t, record.Flushed)
			assert.Equal(t, http.StatusAccepted, record.Code)
			assert.Equal(t, "fixture stream event", record.Body.String())
		})
	}
}

func TestUsageDrainRejectsBudgetThatCannotBeReadFromReplay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		get   func() (io.ReadCloser, error)
		close bool
	}{
		{name: "unavailable body replay", get: func() (io.ReadCloser, error) { return nil, errors.New("fixture cannot replay") }},
		{name: "malformed budget JSON", close: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = `{"max_tokens":16}`
			req, err := http.NewRequest(http.MethodPost, "https://provider.example.test", strings.NewReader(body))
			require.NoError(t, err)
			replay := &malformedUsageDrainReplay{Reader: strings.NewReader("{")}
			req.GetBody = tc.get
			if req.GetBody == nil {
				req.GetBody = func() (io.ReadCloser, error) { return replay, nil }
			}
			env := &config.EnvConfig{UsageDrainTimeoutMs: 100, ServiceContext: context.Background()}
			got, lifetime := prepareUsageDrainRequest(req, env, true, false)
			require.Nil(t, lifetime)
			assert.Same(t, req, got)
			assert.Equal(t, tc.close, replay.closed)
			preserved, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, body, string(preserved))
		})
	}
}

type malformedUsageDrainReplay struct {
	io.Reader
	closed bool
}

func (r *malformedUsageDrainReplay) Close() error {
	r.closed = true
	return nil
}
