package copilot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOAuthRequestsReportTransportReadAndDecodeFailures(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		response func() (*http.Response, error)
		want     string
	}{
		{"transport", func() (*http.Response, error) { return nil, errors.New("fixture dial failed") }, "fixture dial failed"},
		{"read", func() (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(errors.New("fixture read failed")))}, nil
		}, "fixture read failed"},
		{"status", func() (*http.Response, error) {
			return exchangeResponse(http.StatusServiceUnavailable, `{"message":"unavailable"}`), nil
		}, "503"},
		{"decode", func() (*http.Response, error) { return exchangeResponse(http.StatusOK, `{`), nil }, "unexpected end"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client := NewOAuthClient(nil)
			require.NotNil(t, client.HTTPClient)
			client.ClientID = " "
			client.HTTPClient = &http.Client{Transport: tokenConcurrencyTransport(func(req *http.Request) (*http.Response, error) {
				require.Contains(t, []string{userURL, deviceCodeURL, accessTokenURL}, req.URL.String())
				return scenario.response()
			})}
			user, err := client.VerifyUser(t.Context(), "fixture-oauth-token")
			require.ErrorContains(t, err, scenario.want)
			require.Nil(t, user)
			device, err := client.RequestDeviceCode(t.Context())
			require.ErrorContains(t, err, scenario.want)
			require.Nil(t, device)
			token, err := client.PollAccessToken(t.Context(), "fixture-device-code")
			require.ErrorContains(t, err, scenario.want)
			require.Nil(t, token)
		})
	}
}

func TestTokenExchangeFallsBackForExpiredMetadataAndRejectsMissingToken(t *testing.T) {
	now := time.Date(2026, time.May, 5, 12, 0, 0, 0, time.UTC)
	manager := NewTokenManager(&http.Client{Transport: tokenConcurrencyTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, copilotTokenURL, req.URL.String())
		switch req.Header.Get("Authorization") {
		case "Bearer fixture-expired":
			return exchangeResponse(http.StatusOK, `{"token":"fixture-new","expires_at":1,"refresh_in":3600}`), nil
		case "Bearer fixture-empty":
			return exchangeResponse(http.StatusOK, `{"expires_at":0}`), nil
		default:
			t.Fatal("unexpected test credential")
			return nil, nil
		}
	})})
	manager.now = func() time.Time { return now }
	token, baseURL, err := manager.ResolveToken(t.Context(), "fixture-expired")
	require.NoError(t, err)
	require.Equal(t, "fixture-new", token)
	require.Equal(t, DefaultAPIBaseURL, baseURL)
	saved := manager.cache[tokenCacheKey("fixture-expired")]
	require.Equal(t, now.Add(30*time.Minute), saved.ExpiresAt)
	require.Equal(t, now.Add(29*time.Minute), saved.RefreshAt)

	token, baseURL, err = manager.ResolveToken(t.Context(), "fixture-empty")
	require.ErrorContains(t, err, "token")
	require.Empty(t, token)
	require.Empty(t, baseURL)
	require.NotContains(t, manager.cache, tokenCacheKey("fixture-empty"))
}

func TestCopilotDiagnosticsSeparatesTokenAndCatalogTransportFailures(t *testing.T) {
	for _, failAt := range []string{copilotTokenURL, DefaultAPIBaseURL + "/models"} {
		t.Run(failAt, func(t *testing.T) {
			failed := errors.New("fixture network interruption")
			client := &http.Client{Transport: tokenConcurrencyTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == failAt {
					return nil, failed
				}
				switch req.URL.String() {
				case userURL:
					return exchangeResponse(http.StatusOK, `{"login":"fixture","id":1}`), nil
				case copilotTokenURL:
					return exchangeResponse(http.StatusOK, `{"token":"fixture-token"}`), nil
				default:
					t.Fatal("unexpected diagnostic network request")
					return nil, nil
				}
			})}
			got, err := Diagnose(context.Background(), client, "fixture-github", "", false)
			require.NoError(t, err)
			require.NotNil(t, got.GitHubUser)
			if failAt == copilotTokenURL {
				require.Equal(t, string(TokenErrorUnknown), got.TokenErrorKind)
				require.Contains(t, got.TokenError, failed.Error())
				require.Empty(t, got.ModelsError)
				return
			}
			require.Empty(t, got.TokenError)
			require.Contains(t, got.ModelsError, failed.Error())
			require.Zero(t, got.ModelsStatus)
		})
	}
}

func exchangeResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCopilotCatalogRetriesAfterUnreadableOrInvalidModelsResponse(t *testing.T) {
	var attempts int
	resolver := NewEndpointResolver(func(context.Context, string, string) (string, string, error) {
		return "fixture-model-token", "", nil
	}, &http.Client{Transport: tokenConcurrencyTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, DefaultAPIBaseURL+"/models", req.URL.String())
		require.Equal(t, "Bearer fixture-model-token", req.Header.Get("Authorization"))
		attempts++
		switch attempts {
		case 1:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(errors.New("fixture catalog read failed")))}, nil
		case 2:
			return exchangeResponse(http.StatusOK, `{"data":`), nil
		default:
			return exchangeResponse(http.StatusOK, `{"data":[{"id":"fixture-model","supported_endpoints":["/chat/completions"]}]}`), nil
		}
	})})

	token, base, models, err := resolver.Models(t.Context(), "fixture-oauth", "")
	require.ErrorContains(t, err, "fixture catalog read failed")
	require.Empty(t, models)
	require.Equal(t, "fixture-model-token", token)
	require.Equal(t, DefaultAPIBaseURL, base)
	_, _, models, err = resolver.Models(t.Context(), "fixture-oauth", "")
	require.ErrorContains(t, err, "invalid catalog")
	require.Empty(t, models)

	_, _, modelProtocol, path, err := resolver.Resolve(t.Context(), "fixture-oauth", "", "fixture-model", "")
	require.NoError(t, err)
	require.Equal(t, "chat", modelProtocol)
	require.Equal(t, "/chat/completions", path)
	require.Equal(t, 3, attempts)

	_, _, _, err = resolver.Models(t.Context(), "fixture-oauth", "")
	require.NoError(t, err)
	require.Equal(t, 3, attempts)
}
