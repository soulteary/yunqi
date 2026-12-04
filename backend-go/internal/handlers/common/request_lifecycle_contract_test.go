package common

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRequestBodyRejectsAndDrainsOversizedInput(t *testing.T) {
	const body = `{"model":"fixture","input":"This request will exceed the configured cap"}`
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	reader := strings.NewReader(body)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", reader))
	got, err := ReadRequestBody(c, 16)
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Zero(t, reader.Len(), "remaining request data must be drained before reuse")
}

func TestRequestBodyBoundsDecodedDataAndRejectsInvalidEncoding(t *testing.T) {
	plain := `{"input":"` + strings.Repeat("a", 96) + `"}`
	compressed := gzipRequestFixture(t, plain)
	require.Less(t, len(compressed), 64)
	for _, tc := range []struct {
		name   string
		data   []byte
		limit  int64
		status int
	}{
		{name: "decoded body below limit", data: compressed, limit: 128, status: http.StatusOK},
		{name: "decoded body exceeds limit", data: compressed, limit: 64, status: http.StatusRequestEntityTooLarge},
		{name: "invalid compression", data: []byte("invalid gzip"), limit: 64, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(tc.data))
			req.Header.Set("Content-Encoding", "gzip")
			httpbridge.SetRequest(c, req)
			got, err := ReadRequestBody(c, tc.limit)
			if tc.status != http.StatusOK {
				require.Error(t, err)
				assert.Nil(t, got)
				assert.Equal(t, tc.status, rec.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, plain, string(got))
			assert.Empty(t, req.Header.Get("Content-Encoding"))
			reread, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, plain, string(reread))
		})
	}
}

func TestRequestBodyPropagatesReadAndTransformErrors(t *testing.T) {
	readFailure := errors.New("fixture body read error")
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", iotest.ErrReader(readFailure))
	httpbridge.SetRequest(c, req)
	_, err := ReadRequestBody(c, 128)
	assert.ErrorIs(t, err, readFailure)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = httptest.NewRecorder()
	c, _ = httpbridge.TestContext(rec)
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"input":"hello"}`))
	httpbridge.SetRequest(c, req)
	transformFailure := errors.New("fixture transform error")
	_, err = readRequestBody(c, 128, func([]byte) ([]byte, error) { return nil, transformFailure })
	assert.ErrorIs(t, err, transformFailure)
	assert.False(t, httpbridge.Writer(c).Written())
}

func TestUpstreamErrorPassthroughDecodesAndRedactsBody(t *testing.T) {
	compressed := gzipRequestFixture(t, `{"error":{"type":"denied","message":"Request was denied","api_key":"fixture-value"}}`)
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header: http.Header{
			"Content-Encoding": {"gzip"},
			"Content-Length":   {strconv.Itoa(len(compressed))},
			"X-Request-Id":     {"upstream-fixture"},
		},
		Body: io.NopCloser(bytes.NewReader(compressed)),
	}

	var unused map[string]any
	require.NoError(t, PassthroughJSONResponse(c, resp, &unused))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, rec.Header().Get("Content-Encoding"))
	assert.Empty(t, rec.Header().Get("Content-Length"))
	assert.Equal(t, "upstream-fixture", rec.Header().Get("X-Request-Id"))
	assert.NotContains(t, rec.Body.String(), "fixture-value")
	assert.Equal(t, "Request was denied", gjson.Get(rec.Body.String(), "error.message").String())
	assert.Nil(t, unused)
}

func TestUpstreamErrorPassthroughReplacesUnreadableBody(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	resp := &http.Response{
		StatusCode: http.StatusBadGateway,
		Body:       io.NopCloser(iotest.ErrReader(errors.New("fixture upstream read error"))),
	}
	require.NoError(t, PassthroughResponse(c, resp))
	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
	assert.NotContains(t, rec.Body.String(), "fixture upstream read error")
}

func TestSendStreamingRequestRecordsConnectionAndFirstResponseByte(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	var mu sync.Mutex
	var callbacks []string
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		callbacks = append(callbacks, event)
	}
	trace := &RequestLifecycleTrace{
		OnConnected:         func() { record("connected") },
		OnFirstResponseByte: func() { record("first byte") },
	}
	req, err := http.NewRequest(http.MethodGet, upstream.URL, nil)
	require.NoError(t, err)
	resp, err := SendRequestWithLifecycleTrace(req, &config.UpstreamConfig{ServiceType: "claude"}, &config.EnvConfig{}, true, "Messages", trace)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.NotNil(t, trace.finishFirstContentWait)
	defer trace.finishFirstContentWait()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "data: [DONE]\n\n", string(got))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"connected", "first byte"}, callbacks)
}

func TestLimitedLogBufferKeepsPrefixAndCountsTruncatedBytes(t *testing.T) {
	buf := NewLimitedLogBuffer(8)
	for _, chunk := range []string{"abc", "defghi", "jk"} {
		n, err := buf.WriteString(chunk)
		require.NoError(t, err)
		assert.Len(t, chunk, n)
	}
	assert.Len(t, buf.Bytes(), 8)
	assert.Equal(t, "abcdefgh", string(buf.Bytes()))
	assert.Contains(t, buf.String(), "truncated upstream stream log at 8/11 bytes")
}

func gzipRequestFixture(t *testing.T, value string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := io.WriteString(writer, value)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}
