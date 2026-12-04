package images

import (
	"context"
	"errors"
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
	"github.com/stretchr/testify/require"
)

func TestImagesProxyRejectsMissingCredentialsBeforeUpstreamSelection(t *testing.T) {
	upstream := config.UpstreamConfig{Name: "no-credentials", BaseURL: "http://127.0.0.1:1", ServiceType: "openai", Status: "active"}
	proxy, usage := newImagesProxyFixture(t, upstream)
	rejected := imagesProxyRequest(proxy, "/v1/images/generations", fixtureImageGeneration, "unauthorized-fixture-key")
	require.Equal(t, http.StatusUnauthorized, rejected.Code)
	missing := imagesProxyRequest(proxy, "/v1/images/generations", fixtureImageGeneration, "test-key")
	require.Equal(t, http.StatusServiceUnavailable, missing.Code)
	require.Contains(t, missing.Body.String(), "No API keys configured")
	assertImagesProxyMetrics(t, usage, 0, 0)
}

func TestImagesStreamPreflightDistinguishesEmptyAndCompleteShortResponses(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          error
	}{
		{"empty stream", "", common.ErrEmptyStreamResponse},
		{"single complete chunk", "one complete image event", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				response := &http.Response{Body: io.NopCloser(strings.NewReader(tc.content))}
				data, _, _, err := preflightImagesStream(response, common.StreamPreflightTimeouts{FirstContentTimeoutMs: 100, InactivityTimeoutMs: 100})
				require.ErrorIs(t, err, tc.want)
				require.Equal(t, tc.content, string(data))
			})
		})
	}
}

func TestImagesStreamPropagatesWriteFailuresAtItsCommitBoundary(t *testing.T) {
	writeFailure := errors.New("fixture response write failed")
	for _, tc := range []struct {
		name           string
		writeFailureAt int
		failure, want  error
		wantBody       string
	}{
		{"buffered initial chunk", 1, writeFailure, writeFailure, ""},
		{"chunk after commit", 2, writeFailure, writeFailure, "begin"},
		{"downstream disconnect after commit", 2, io.ErrClosedPipe, context.Canceled, "begin"},
		{"completed stream", 0, nil, nil, "beginend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &imageRequestWriteFailure{ResponseRecorder: httptest.NewRecorder(), failureAt: tc.writeFailureAt, err: tc.failure}
			ctx, _ := httpbridge.TestContext(writer)
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(io.MultiReader(strings.NewReader("begin"), strings.NewReader("end")))}
			envCfg := &config.EnvConfig{EnableResponseLogs: true}
			err := passthroughStreamingResponseWithLog(ctx, response, envCfg, time.Now(), common.StreamPreflightTimeouts{})
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.wantBody, writer.Body.String())
		})
	}
}

type imageRequestWriteFailure struct {
	*httptest.ResponseRecorder
	calls, failureAt int
	err              error
}

func (w *imageRequestWriteFailure) Write(body []byte) (int, error) {
	w.calls++
	if w.calls == w.failureAt {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(body)
}
