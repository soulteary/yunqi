package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapabilityProbeFailureKeepsTheProviderStatusAndMessage(t *testing.T) {
	const body = `{"error":{"message":"fixture quota exhausted"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/limited" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	channel := &config.UpstreamConfig{BaseURL: server.URL, ServiceType: "openai"}
	tests := []struct {
		name, path, protocol, wantBody, wantError, wantClass string
		wantStatus                                           int
	}{
		{"provider rate limit", "/limited", "chat", body, "HTTP 429", "rate_limited", http.StatusTooManyRequests},
		{"unregistered stream protocol", "/ok", "unknown", "", "unsupported protocol provider", "http_error_200", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+tt.path, nil)
			require.NoError(t, err)
			success, streaming, status, responseBody, model, err := sendAndCheckStream(t.Context(), channel, req, tt.protocol)
			require.ErrorContains(t, err, tt.wantError)
			assert.False(t, success)
			assert.False(t, streaming)
			assert.Empty(t, model)
			assert.Equal(t, tt.wantStatus, status)
			assert.Equal(t, tt.wantBody, string(responseBody))
			assert.Equal(t, tt.wantClass, classifyError(err, status, t.Context()))
		})
	}
}

func TestCapabilityProbeErrorClassificationDistinguishesStreamAndTransportFailures(t *testing.T) {
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	require.ErrorIs(t, expired.Err(), context.DeadlineExceeded)
	assert.Equal(t, "timeout", classifyError(nil, http.StatusTooManyRequests, expired))
	for _, tt := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("stream: %w", common.ErrStreamFirstContentTimeout), "stream_first_content_timeout"},
		{fmt.Errorf("stream: %w", common.ErrStreamStalled), "stream_stalled"},
		{errors.New("dial deadline exceeded"), "timeout"},
		{errors.New("connection reset"), "request_failed: connection reset"},
		{nil, "request_failed"},
	} {
		assert.Equal(t, tt.want, classifyError(tt.err, 0, t.Context()))
	}
}
