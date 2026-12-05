package common

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

type fixtureRequestReadFailure struct{ error }

func (r fixtureRequestReadFailure) Read([]byte) (int, error) { return 0, r.error }
func (fixtureRequestReadFailure) Close() error               { return nil }

func TestRequestBodyReturnsTransformFailureBeforeReadingEffectivePayload(t *testing.T) {
	const content = `{"model":"fixture-original"}`
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/fixture", bytes.NewBufferString(content)))
	stop := errors.New("fixture transformation failed")
	body, err := readRequestBody(c, 4096, func(input []byte) ([]byte, error) {
		require.Equal(t, content, string(input))
		return []byte(`{"model":"fixture-altered"}`), stop
	})
	require.ErrorIs(t, err, stop)
	require.Nil(t, body)
	require.Empty(t, recorder.Body.String())
	require.Equal(t, []byte("fallback"), GetEffectiveRequestBody(c, []byte("fallback")))
}

func TestJSONPassthroughReturnsReadErrorWhenDrainingMalformedResponse(t *testing.T) {
	readError := errors.New("fixture upstream read interrupted")
	body := io.NopCloser(io.MultiReader(bytes.NewBufferString("`fixture"), fixtureRequestReadFailure{readError}))
	response := &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
	}
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	var result map[string]any
	require.ErrorIs(t, PassthroughJSONResponse(c, response, &result), readError)
	require.Nil(t, result)
	require.Equal(t, "`fixture", recorder.Body.String())
	require.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
}

func TestRequestSignatureSanitizerPreservesMixedContentAndNumericValues(t *testing.T) {
	body := []byte(`{"id":9007199254740993,"messages":[null,{"content":"fixture intact"},{"content":[42,{"type":"text","text":"fixture content","signature":""},{"type":"thinking","thinking":"fixture thought","signature":""}]}]}`)
	out, changed := RemoveEmptySignatures(body, true, "Messages")
	require.True(t, changed)
	require.Contains(t, string(out), "9007199254740993")
	require.JSONEq(t, `{"id":9007199254740993,"messages":[null,{"content":"fixture intact"},{"content":[42,{"type":"text","text":"fixture content"},{"type":"thinking","thinking":"fixture thought","signature":""}]}]}`, string(out))
	for _, unchanged := range []string{`{`, `{"messages":{}}`, `{"messages":[{"content":[{"type":"text","signature":"fixture nonempty"}]}]}`} {
		result, changed := RemoveEmptySignatures([]byte(unchanged), true, "Messages")
		require.False(t, changed)
		require.Equal(t, unchanged, string(result))
	}
}

func TestRequestThinkingSanitizerPreservesMixedInputAndReportsChanges(t *testing.T) {
	for _, test := range []struct{ input, output string }{
		{`{"messages":[null,{"role":"assistant","content":[42,{"type":"thinking"}]},{"role":"user","content":{"type":"thinking"}}]}`,
			`{"messages":[null,{"role":"assistant","content":[42]},{"role":"user","content":[]}]}`},
		{`{"messages":[{"role":"assistant","content":{"type":"thinking"}},{"role":"user","content":"fixture retained"}]}`,
			`{"messages":[{"role":"user","content":"fixture retained"}]}`},
	} {
		result, changed := SanitizeMalformedThinkingBlocks([]byte(test.input), true, "Messages")
		require.True(t, changed)
		require.JSONEq(t, test.output, string(result))
	}
	for _, unchanged := range []string{`{"messages":{}}`, `{"messages":[{"content":[{"type":"thinking","thinking":"fixture valid","signature":"fixture signature"}]}]}`} {
		result, changed := SanitizeMalformedThinkingBlocks([]byte(unchanged), true, "Messages")
		require.False(t, changed)
		require.Equal(t, unchanged, string(result))
	}
}

func TestRequestMetadataLeavesUnusableEncodedUserIDAndOtherFieldsIntact(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"malformed request", `{`},
		{"empty object string", `{"metadata":{"user_id":"{}"}}`},
		{"unusable fields", `{"metadata":{"user_id":"{\"name\":42,\"optional\":\"\"}"},"limit":9007199254740993}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.body, string(NormalizeMetadataUserID([]byte(test.body))))
		})
	}
	const id = "fixture-user-id"
	require.Equal(t, id, ExtractUserID([]byte(`{"metadata":{"user_id":"`+id+`"}}`)))
	require.Empty(t, ExtractUserID([]byte(`{"metadata":{"user_id":9}}`)))
}

func TestDefaultLogBufferAcceptsWritesWhenCaptureIsAbsent(t *testing.T) {
	var disabled *LimitedLogBuffer
	size, err := disabled.WriteString("fixture diagnostic")
	require.NoError(t, err)
	require.Equal(t, len("fixture diagnostic"), size)
	require.Zero(t, disabled.Len())
	require.Nil(t, disabled.Bytes())
	require.Empty(t, disabled.String())

	capture := NewLimitedLogBuffer(0)
	size, err = capture.WriteString("fixture diagnostic")
	require.NoError(t, err)
	require.Equal(t, size, capture.Len())
	require.Equal(t, "fixture diagnostic", string(capture.Bytes()))
}

func TestRequestSuspensionRequiresEveryKeyToBeOpenOnThisEndpoint(t *testing.T) {
	manager := metrics.NewMetricsManagerWithConfig(10, 0.5)
	t.Cleanup(manager.Stop)
	const endpoint, service = "https://fixture.invalid", "openai"
	const first, second = "fixture-first-key", "fixture-second-key"
	require.False(t, AreAllKeysSuspended(manager, endpoint, nil, service))
	for _, key := range []string{first, second} {
		for range 5 {
			manager.RecordFailure(endpoint, key, service, "")
		}
	}
	require.True(t, AreAllKeysSuspended(manager, endpoint, []string{first, second}, service))
	require.False(t, AreAllKeysSuspended(manager, endpoint, []string{first, "fixture-new"}, service))
	require.False(t, AreAllKeysSuspended(manager, "https://different.invalid", []string{first, second}, service))
}
