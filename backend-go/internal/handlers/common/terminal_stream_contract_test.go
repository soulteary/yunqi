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

func TestStreamTerminalGuardSuppressesDuplicateChatDone(t *testing.T) {
	const done = "data: [DONE]\n\n"
	prefix := terminalGuardPrefixes["chat"]
	ending := terminalGuardEnds["chat"]
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(prefix + ending))}
	writer := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(writer)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	_, err := withStreamTerminalGuard(c, resp, "chat", "chat", func() (*types.Usage, error) {
		if _, err := io.ReadAll(resp.Body); err != nil {
			return nil, err
		}
		_, err := io.WriteString(httpbridge.Writer(c), prefix+ending+done+done)
		return nil, err
	})
	require.NoError(t, err)
	assert.Equal(t, prefix+ending, writer.Body.String())
}

func TestStreamTerminalGuardCannotWriteSuccessAfterProviderFailure(t *testing.T) {
	for _, data := range []string{
		`{"type":"response.completed","response":{"status":"failed"}}`,
		`{"type":"response.completed","response":{"error":{"message":"fixture upstream rejected response"}}}`,
	} {
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
			terminalGuardPrefixes["responses"] + "data: " + data + "\n\n"))}
		writer := httptest.NewRecorder()
		c, _ := httpbridge.TestContext(writer)
		httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
		_, err := withStreamTerminalGuard(c, resp, "responses", "chat", func() (*types.Usage, error) {
			if _, err := io.ReadAll(resp.Body); err != nil {
				return nil, err
			}
			if _, err := io.WriteString(httpbridge.Writer(c), terminalGuardPrefixes["chat"]); err != nil {
				return nil, err
			}
			_, err := io.WriteString(httpbridge.Writer(c), terminalGuardEnds["chat"])
			return nil, err
		})
		require.ErrorIs(t, err, ErrStreamUnexpectedEOF)
		body := writer.Body.String()
		assert.Contains(t, body, terminalGuardPrefixes["chat"])
		assert.Contains(t, body, `"code":"upstream_failed"`)
		assert.NotContains(t, body, `"finish_reason":"stop"`)
		assert.Equal(t, 1, strings.Count(body, "data: [DONE]"))
	}
}
