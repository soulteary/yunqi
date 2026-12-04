package images

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestMultipartImageRequestUsesTextFieldsAndKeepsTheDefaultModel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields [][2]string
		model  string
		stream bool
	}{
		{"omitted model uses default", nil, "gpt-image-2", false},
		{"explicit streaming model", [][2]string{{"model", "uploaded-image"}, {"stream", "TRUE"}}, "uploaded-image", true},
		{"false stream flag", [][2]string{{"model", "  "}, {"stream", "false"}}, "gpt-image-2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, mediaType := imageMultipartFixture(t, tc.fields...)
			recorder := httptest.NewRecorder()
			ctx, _ := httpbridge.TestContext(recorder)
			req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
			req.Header.Set("Content-Type", mediaType)
			httpbridge.SetRequest(ctx, req)
			model, stream, ok := parseImagesRequest(ctx, body, mediaType, operationEdits)
			require.True(t, ok, recorder.Body.String())
			require.Equal(t, tc.model, model)
			require.Equal(t, tc.stream, stream)
			require.Empty(t, recorder.Body.String())
		})
	}
}

func TestMultipartImageRequestReportsStructuralFailures(t *testing.T) {
	const contentType = "multipart/form-data; boundary=fixture-boundary"
	const badHeader = "--fixture-boundary\r\nInvalid Part Header\r\n\r\nvalue\r\n--fixture-boundary--\r\n"
	const partialFile = "--fixture-boundary\r\nContent-Disposition: form-data; name=\"image\"; filename=\"input.png\"\r\n\r\ntruncated-content"
	for _, tc := range []struct {
		name, mediaType, body, stage, reason string
	}{
		{"boundary absent", "multipart/form-data", "", "missing_boundary", "missing_boundary"},
		{"malformed part headers", contentType, badHeader, "next_part", "malformed_multipart"},
		{"truncated file", contentType, partialFile, "read_part", "unexpected_eof"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.body)
			err := validateMultipartBody(body, tc.mediaType)
			require.Error(t, err)
			stage, reason := describeMultipartDiagnostic(err)
			require.Equal(t, tc.stage, stage)
			require.Equal(t, tc.reason, reason)
			recorder := httptest.NewRecorder()
			ctx, _ := httpbridge.TestContext(recorder)
			req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
			req.Header.Set("Content-Type", tc.mediaType)
			httpbridge.SetRequest(ctx, req)
			model, stream, ok := parseImagesRequest(ctx, body, tc.mediaType, operationEdits)
			require.False(t, ok)
			require.Empty(t, model)
			require.False(t, stream)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Contains(t, recorder.Body.String(), `"code":"invalid_multipart"`)
		})
	}

	invalidMedia := validateMultipartBody(nil, "multipart/form-data; boundary=")
	stage, reason := describeMultipartDiagnostic(invalidMedia)
	require.Equal(t, "parse_media_type", stage)
	require.Equal(t, "invalid_content_type", reason)

	for _, body := range []string{badHeader, partialFile} {
		output, mediaType, err := rewriteMultipartFormField([]byte(body), contentType, "model", "provider-model")
		require.Error(t, err)
		stage, _ := describeMultipartDiagnostic(err)
		require.Equal(t, "rewrite_field", stage)
		require.Empty(t, mediaType)
		require.Empty(t, output)
	}
	_, ok := extractMultipartField([]byte(partialFile), contentType, "model")
	require.False(t, ok)
	partialModel := "--fixture-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npartial"
	_, ok = extractMultipartField([]byte(partialModel), contentType, "model")
	require.False(t, ok)
}

func TestImagesBuilderRejectsUnreadableProviderRequests(t *testing.T) {
	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil))
	upstream := &config.UpstreamConfig{ServiceType: "openai"}
	for _, tc := range []struct {
		name, endpoint, payload, operation, mediaType string
	}{
		{"bad generation JSON", "https://provider.example.test", "{", operationGenerations, "application/json"},
		{"broken media boundary", "https://provider.example.test", "broken", operationEdits, "multipart/form-data"},
		{"invalid configured URL", "https://%", `{"model":"fixture","prompt":"test"}`, operationGenerations, "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := buildOperationRequest(ctx, upstream, tc.endpoint, "fixture-key", []byte(tc.payload), "image-fixture", tc.operation, tc.mediaType)
			require.Error(t, err)
			require.Nil(t, request)
		})
	}
}

func imageMultipartFixture(t *testing.T, fields ...[2]string) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for _, field := range fields {
		require.NoError(t, writer.WriteField(field[0], field[1]))
	}
	file, err := writer.CreateFormFile("image[]", "input.png")
	require.NoError(t, err)
	_, err = io.WriteString(file, "fixture image bytes")
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buffer.Bytes(), writer.FormDataContentType()
}
