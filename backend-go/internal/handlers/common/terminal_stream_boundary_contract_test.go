package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTerminalGuardOmitsUnknownProtocolAndRejectsInvalidEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, source, outlet string
		wantError            error
	}{
		{name: "unknown source", source: "local", outlet: "chat"},
		{name: "unknown outlet", source: "chat", outlet: "local"},
		{name: "invalid gzip", source: "openai", outlet: "chat", wantError: ErrInvalidResponseBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/fixture", nil))
			raw := io.NopCloser(strings.NewReader("not a gzip stream"))
			resp := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: raw}
			original := httpbridge.Writer(c)
			wantUsage := &types.Usage{InputTokens: 3}
			called := false
			got, err := withStreamTerminalGuard(c, resp, tc.source, tc.outlet, func() (*types.Usage, error) {
				called = true
				assert.Same(t, original, httpbridge.Writer(c))
				assert.Equal(t, raw, resp.Body)
				return wantUsage, nil
			})
			assert.Same(t, original, httpbridge.Writer(c))
			if tc.wantError != nil {
				require.ErrorIs(t, err, tc.wantError)
				assert.Nil(t, got)
				assert.False(t, called)
				return
			}
			require.NoError(t, err)
			assert.Same(t, wantUsage, got)
			assert.True(t, called)
		})
	}
}

func TestTerminalGuardPreservesCRLFAndRejectsTruncatedOutput(t *testing.T) {
	validFrame := strings.ReplaceAll(terminalGuardEnds["responses"], "\n", "\r\n")
	for _, tc := range []struct {
		name, frame string
		wantError   error
	}{
		{name: "complete CRLF terminal", frame: validFrame},
		{name: "truncated converted terminal", frame: "data: {\"type\":\"response.completed\"", wantError: ErrStreamUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validFrame))}
			_, err := withStreamTerminalGuard(c, resp, "copilot", "responses", func() (*types.Usage, error) {
				_, err := io.Copy(io.Discard, resp.Body)
				require.NoError(t, err)
				n, err := httpbridge.Writer(c).WriteString(tc.frame)
				require.NoError(t, err)
				assert.Equal(t, len(tc.frame), n)
				return nil, nil
			})
			if tc.wantError != nil {
				require.ErrorIs(t, err, tc.wantError)
				assert.ErrorIs(t, err, ErrEmptyStreamResponse)
				assert.Empty(t, recorder.Body.String())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, validFrame, recorder.Body.String())
		})
	}
}

func TestTerminalGuardDisallowsSuccessAfterNestedProviderError(t *testing.T) {
	for _, tc := range []struct {
		name, source, failed string
	}{
		{name: "responses nested error", source: "responses", failed: "data: {\"response\":{\"error\":{\"message\":\"fixture failure\"}}}\n\n"},
		{name: "gemini invalid finish reason", source: "gemini", failed: "data: {\"candidates\":[{\"finishReason\":{}}]}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.failed))}
			_, err := withStreamTerminalGuard(c, resp, tc.source, "chat", func() (*types.Usage, error) {
				_, err := io.Copy(io.Discard, resp.Body)
				require.NoError(t, err)
				_, err = httpbridge.Writer(c).WriteString(terminalGuardPrefixes["chat"])
				require.NoError(t, err)
				_, err = httpbridge.Writer(c).WriteString(terminalGuardEnds["chat"])
				return nil, err
			})
			require.ErrorIs(t, err, ErrStreamUnexpectedEOF)
			assert.ErrorContains(t, err, "upstream_failed")
			assert.Contains(t, recorder.Body.String(), "hello")
			assert.Contains(t, recorder.Body.String(), "upstream_stream_error")
			assert.NotContains(t, recorder.Body.String(), "\"finish_reason\":\"stop\"")
			assert.Equal(t, 1, strings.Count(recorder.Body.String(), "data: [DONE]"))
		})
	}
}
