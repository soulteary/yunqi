package images

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestImagesResponseConversionPreservesMetadataAndMultipartUsage(t *testing.T) {
	body, mediaType := imageMultipartFixture(t, [2]string{"quality", "high"}, [2]string{"size", "1024x1024"}, [2]string{"response_format", "b64_json"})
	const provider = `{"data":[null,{"b64_json":"Yg=="},{"revised_prompt":"preserved"},{"url":"data:image/png;base64,YQ=="}],"usage":{"input_tokens":12,"output_tokens":3}}`
	upstream := &config.UpstreamConfig{ConvertImageURLToB64JSON: true}
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(provider))}},
		Body:       io.NopCloser(strings.NewReader(provider)),
	}
	usage, err := handleSuccess(ctx, response, &config.EnvConfig{}, time.Now(), false, common.StreamPreflightTimeouts{}, upstream, body, mediaType)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, strconv.Itoa(recorder.Body.Len()), response.Header.Get("Content-Length"))
	require.JSONEq(t, `{"data":[null,{"b64_json":"Yg=="},{"revised_prompt":"preserved"},{"b64_json":"YQ=="}],"usage":{"input_tokens":12,"output_tokens":3}}`, recorder.Body.String())
	require.NotNil(t, usage)
	require.Equal(t, 12, usage.InputTokens)
	require.Equal(t, 3, usage.OutputTokens)
	require.Len(t, usage.ImageUnits, 1)
	require.Equal(t, 2, usage.ImageUnits[0].Count)
	require.Equal(t, "high", usage.ImageUnits[0].Quality)
	require.Equal(t, "1024x1024", usage.ImageUnits[0].Size)
	require.NotNil(t, usage.Provenance)
	require.JSONEq(t, `{"input_tokens":12,"output_tokens":3}`, string(usage.Provenance.RawUsage))
}

func TestImagesResponseConversionInvalidMediaDoesNotCommit(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	response := &http.Response{StatusCode: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"data":[{"url":"data:image/png;base64,invalid%%%"}]}`))}
	upstream := &config.UpstreamConfig{ConvertImageURLToB64JSON: true}
	usage, err := handleSuccess(ctx, response, &config.EnvConfig{}, time.Now(), false, common.StreamPreflightTimeouts{}, upstream, []byte(`{"response_format":"b64_json"}`), "application/json")
	require.ErrorIs(t, err, common.ErrInvalidResponseBody)
	require.Nil(t, usage)
	require.Empty(t, recorder.Body.String())
	require.Empty(t, recorder.Header().Get("Content-Type"))
}

func TestImagesResponseHandlesUnmeteredProviderBodies(t *testing.T) {
	for _, tc := range []struct{ name, media, provider string }{
		{"non JSON provider body", "image/png", "\x89PNG\r\n\x1a\nfixture"},
		{"JSON metadata only", "application/json", `{"created":42}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := httpbridge.TestContext(recorder)
			response := &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{"Content-Type": {tc.media}},
				Body: io.NopCloser(strings.NewReader(tc.provider))}
			usage, err := handleSuccess(ctx, response, &config.EnvConfig{}, time.Now(), false, common.StreamPreflightTimeouts{}, nil, nil, "")
			require.NoError(t, err)
			require.Nil(t, usage)
			require.Equal(t, http.StatusAccepted, recorder.Code)
			require.Equal(t, tc.media, recorder.Header().Get("Content-Type"))
			require.Equal(t, tc.provider, recorder.Body.String())
		})
	}
}

func TestImagesResponseReadErrorReturnsGatewayError(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	cause := errors.New("fixture read failure")
	body := &imageResponseFailingBody{err: cause}
	response := &http.Response{StatusCode: http.StatusOK, Body: body}
	usage, err := handleSuccess(ctx, response, &config.EnvConfig{}, time.Now(), false, common.StreamPreflightTimeouts{}, nil, nil, "")
	require.ErrorIs(t, err, cause)
	require.Nil(t, usage)
	require.True(t, body.closed)
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	var got struct{ Error struct{ Message string } }
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
	require.Equal(t, "Failed to read response", got.Error.Message)
}

type imageResponseFailingBody struct {
	err    error
	closed bool
}

func (body *imageResponseFailingBody) Read([]byte) (int, error) { return 0, body.err }
func (body *imageResponseFailingBody) Close() error             { body.closed = true; return nil }

func TestImageDownloadRejectsOversizeAndInterruptedBodies(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/interrupted" {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "short")
			return
		}
		const chunkBytes = 64 * 1024
		chunk := strings.Repeat("a", chunkBytes)
		for remaining := maxImageDownloadBytes + 1; remaining > 0; remaining -= chunkBytes {
			if _, err := io.WriteString(w, chunk[:min(remaining, chunkBytes)]); err != nil {
				return
			}
		}
	}))
	t.Cleanup(fixture.Close)
	for _, tc := range []struct{ path, message string }{
		{"/interrupted", "unexpected EOF"},
		{"/oversize", fmt.Sprintf("image download exceeds %d bytes", maxImageDownloadBytes)},
	} {
		encoded, err := downloadImageAsBase64(t.Context(), fixture.URL+tc.path, &config.UpstreamConfig{})
		require.ErrorContains(t, err, tc.message)
		require.Empty(t, encoded)
	}
}
