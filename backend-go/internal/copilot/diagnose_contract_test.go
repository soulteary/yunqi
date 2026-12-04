package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDiagnoseExchangesCredentialsAndLimitsModelsPreview(t *testing.T) {
	var requested []string
	client := &http.Client{Transport: tokenConcurrencyTransport(func(request *http.Request) (*http.Response, error) {
		requested = append(requested, request.URL.String())
		switch request.URL.String() {
		case userURL:
			require.Equal(t, "Bearer fixture-github", request.Header.Get("Authorization"))
			return diagnosticResponse(http.StatusOK, `{"login":"fixture-user","id":71}`), nil
		case copilotTokenURL:
			require.Equal(t, "Bearer fixture-github", request.Header.Get("Authorization"))
			return diagnosticResponse(http.StatusOK, `{"token":"fixture-copilot","expires_at":`+epochIn(time.Hour)+`,"endpoints":{"api":"https://copilot.fixture.invalid"}}`), nil
		case "https://copilot.fixture.invalid/models":
			require.Equal(t, http.MethodGet, request.Method)
			require.Equal(t, "Bearer fixture-copilot", request.Header.Get("Authorization"))
			require.Equal(t, "vscode-chat", request.Header.Get("Copilot-Integration-Id"))
			return diagnosticResponse(http.StatusServiceUnavailable, strings.Repeat("a", 600)), nil
		default:
			t.Fatalf("unexpected diagnostic request %s", request.URL)
			return nil, nil
		}
	})}
	result, err := Diagnose(t.Context(), client, "  fixture-github  ", "", false)
	require.NoError(t, err)
	require.Equal(t, []string{userURL, copilotTokenURL, "https://copilot.fixture.invalid/models"}, requested)
	require.NotNil(t, result.GitHubUser)
	require.Equal(t, "fixture-user", result.GitHubUser.Login)
	require.Equal(t, http.StatusServiceUnavailable, result.ModelsStatus)
	require.Equal(t, strings.Repeat("a", 256)+"...", result.ModelsBodyPrefix)
	require.Empty(t, result.ModelsError)
	wire, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "fixture-copilot")
	require.NotContains(t, string(wire), "fixture-github")
}

func TestDiagnoseReportsUserAndTokenFailuresWithoutModelsRequest(t *testing.T) {
	var requested []string
	client := &http.Client{Transport: tokenConcurrencyTransport(func(request *http.Request) (*http.Response, error) {
		requested = append(requested, request.URL.String())
		if request.URL.String() == userURL {
			return diagnosticResponse(http.StatusForbidden, `{"message":"user unavailable"}`), nil
		}
		require.Equal(t, copilotTokenURL, request.URL.String())
		return diagnosticResponse(http.StatusUnauthorized, `{"message":"expired fixture token"}`), nil
	})}
	result, err := Diagnose(t.Context(), client, "fixture-github", "", false)
	require.NoError(t, err)
	require.Nil(t, result.GitHubUser)
	require.NotEmpty(t, result.GitHubUserError)
	require.Equal(t, string(TokenErrorGitHubOAuth), result.TokenErrorKind)
	require.NotEmpty(t, result.TokenError)
	require.Empty(t, result.ModelsURL)
	require.Equal(t, []string{userURL, copilotTokenURL}, requested)

	result, err = Diagnose(t.Context(), client, " ", "", false)
	require.ErrorContains(t, err, "accessToken is required")
	require.Nil(t, result)
	require.Len(t, requested, 2)
}

func TestCopilotModelProbePropagatesReadFailureAndPreservesRuneBoundary(t *testing.T) {
	client := &http.Client{Transport: tokenConcurrencyTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(diagnosticFailingReader{})}, nil
	})}
	status, preview, err := probeModels(context.Background(), client, "https://copilot.fixture.invalid/models", "fixture-copilot")
	require.ErrorContains(t, err, "fixture interrupted response")
	require.Equal(t, http.StatusBadGateway, status)
	require.Empty(t, preview)

	_, _, err = probeModels(context.Background(), client, "://bad url", "fixture-copilot")
	require.Error(t, err)
	require.Equal(t, "模型", truncate("模型", 3))
	require.Equal(t, "模型...", truncate("模型名称", 2))
}

func diagnosticResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

type diagnosticFailingReader struct{}

func (diagnosticFailingReader) Read([]byte) (int, error) {
	return 0, errors.New("fixture interrupted response")
}
