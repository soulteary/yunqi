package utils

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type upstreamModelsFixtureTransport func(*http.Request) (*http.Response, error)

func (f upstreamModelsFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type upstreamModelsUnreadableBody struct {
	readErr error
	closed  bool
}

func (b *upstreamModelsUnreadableBody) Read([]byte) (int, error) {
	return 0, b.readErr
}

func (b *upstreamModelsUnreadableBody) Close() error {
	b.closed = true
	return nil
}

func TestUpstreamWireCatalogFailuresPreserveHTTPStatusAndCloseTheBody(t *testing.T) {
	const endpoint = "https://upstream.example.test/v1/models"
	transportError := errors.New("fixture transport failed")
	calls := 0
	client := &http.Client{Transport: upstreamModelsFixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, endpoint, req.URL.String())
		return nil, transportError
	})}
	status, body, learned, err := FetchUpstreamModels(t.Context(), client, "https://%", nil, nil, false)
	require.Error(t, err)
	require.Zero(t, status)
	require.Nil(t, body)
	require.False(t, learned)
	require.Zero(t, calls)

	status, body, learned, err = FetchUpstreamModels(t.Context(), client, endpoint, nil, nil, false)
	require.ErrorIs(t, err, transportError)
	require.Zero(t, status)
	require.Nil(t, body)
	require.False(t, learned)
	require.Equal(t, 1, calls)

	readError := errors.New("fixture body read failed")
	responseBody := &upstreamModelsUnreadableBody{readErr: readError}
	client.Transport = upstreamModelsFixtureTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "application/json", req.Header.Get("Accept"))
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: responseBody}, nil
	})
	status, body, learned, err = FetchUpstreamModels(t.Context(), client, endpoint, nil, map[string]string{"Accept": "application/json"}, false)
	require.ErrorIs(t, err, readError)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Nil(t, body)
	require.False(t, learned)
	require.True(t, responseBody.closed)
}
