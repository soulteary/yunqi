package images

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImageDownloadValidatesUpstreamResponse(t *testing.T) {
	const pngHeader = "\x89PNG\r\n\x1a\n"
	for _, tc := range []struct {
		name, mediaType, body, wantError string
		status                           int
	}{
		{name: "detect PNG without content type", body: pngHeader, status: http.StatusOK},
		{name: "declared image", mediaType: "image/png", body: pngHeader, status: http.StatusCreated},
		{name: "provider rejection", body: "denied", status: http.StatusForbidden, wantError: "status 403"},
		{name: "declared non-image", mediaType: "text/plain", body: "text", status: http.StatusOK, wantError: "non-image content type"},
		{name: "undetected image", body: "text", status: http.StatusOK, wantError: "non-image body"},
		{name: "empty image", mediaType: "image/png", status: http.StatusOK, wantError: "empty body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "image/*", r.Header.Get("Accept"))
				if tc.mediaType == "" {
					w.Header()["Content-Type"] = nil
				} else {
					w.Header().Set("Content-Type", tc.mediaType)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			result, err := downloadImageAsBase64(context.Background(), server.URL+"/fixture", &config.UpstreamConfig{})
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Empty(t, result)
				return
			}
			require.NoError(t, err)
			require.Equal(t, base64.StdEncoding.EncodeToString([]byte(tc.body)), result)
		})
	}
}

func TestImageDownloadRejectsMalformedDataAndCanceledRequests(t *testing.T) {
	for _, tc := range []struct{ url, wantError string }{
		{url: "%broken", wantError: "invalid image url"},
		{url: "data:image/png;base64,%%%", wantError: "illegal base64"},
		{url: "data:image/png,unencoded", wantError: "unsupported data image url"},
		{url: "file:///fixture.png", wantError: "unsupported image url scheme"},
	} {
		encoded, err := downloadImageAsBase64(context.Background(), tc.url, nil)
		require.ErrorContains(t, err, tc.wantError)
		require.Empty(t, encoded)
	}

	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	encoded, err := downloadImageAsBase64(ctx, server.URL, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, encoded)
}

func TestImagesStreamTimeoutsPreserveCommitBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		chunks    []string
		wantError error
		wantBody  string
	}{
		{name: "first response chunk missing", wantError: common.ErrStreamFirstContentTimeout},
		{name: "stalled before commit", chunks: []string{"begin"}, wantError: common.ErrStreamStalled},
		{name: "stalled after commit", chunks: []string{"begin", "continue"}, wantError: common.ErrStreamPostCommitStalled, wantBody: "begincontinue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer r.Close()
				defer w.Close()
				go func() {
					for _, chunk := range tc.chunks {
						_, _ = io.WriteString(w, chunk)
					}
				}()
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
				env := &config.EnvConfig{EnableResponseLogs: true}
				err := passthroughStreamingResponseWithLog(c, response, env, time.Now(), common.StreamPreflightTimeouts{FirstContentTimeoutMs: 100, InactivityTimeoutMs: 100})
				require.ErrorIs(t, err, tc.wantError)
				require.Equal(t, tc.wantBody, recorder.Body.String())
				require.Equal(t, tc.wantBody != "", recorder.Flushed)
			})
		})
	}
}
