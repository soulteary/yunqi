package autopilot

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testVolcengineAccessPath = "/api/accounts/acct_test/credentials/cred_test/volcengine-access-key"

func TestManagedVolcengineAccessValidatesBeforeChangingCredentials(t *testing.T) {
	manager := newVolcengineUsageFixture(t)
	original, ok := manager.GetManagedAccountCredential("acct_test", "cred_test")
	require.True(t, ok)
	var calls int
	runner := &AutoDiscoveryRunner{
		volcengineControlPlaneEndpoint: "https://fixture-volcengine.invalid",
		client: &http.Client{Transport: newApiFixtureTransport(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "fixture-volcengine.invalid", req.URL.Host)
			require.Equal(t, "GetPersonalPlan", req.URL.Query().Get("Action"))
			calls++
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader(`{"ResponseMetadata":{"Error":{"Code":"ServiceUnavailable","Message":"fixture control plane unavailable"}}}`)),
			}, nil
		})},
	}
	router := setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager, Runner: runner})
	const replacement = `{"accessKeyId":"fixture-new-id","secretAccessKey":"fixture-new-secret"}`
	for _, test := range []struct {
		path, body string
		status     int
	}{
		{testVolcengineAccessPath, `{"accessKeyId":false}`, http.StatusBadRequest},
		{strings.Replace(testVolcengineAccessPath, "acct_test", "fixture-missing", 1), replacement, http.StatusBadRequest},
		{strings.Replace(testVolcengineAccessPath, "cred_test", "fixture-missing", 1), replacement, http.StatusNotFound},
	} {
		result := performRequest(router, http.MethodPut, test.path, test.body)
		require.Equal(t, test.status, result.Code)
	}
	require.Zero(t, calls)
	result := performRequest(router, http.MethodPut, testVolcengineAccessPath, replacement)
	require.Equalf(t, http.StatusBadRequest, result.Code, "%s", result.Body)
	require.NotContains(t, result.Body.String(), "fixture-new-secret")
	require.Equal(t, 1, calls)
	persisted, ok := manager.GetManagedAccountCredential("acct_test", "cred_test")
	require.True(t, ok)
	require.Equal(t, original.VolcengineAccessKey, persisted.VolcengineAccessKey)
}

func TestManagedVolcengineAccessClearKeepsInferenceCredential(t *testing.T) {
	manager := newVolcengineUsageFixture(t)
	router := setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager})
	unknown := strings.Replace(testVolcengineAccessPath, "cred_test", "fixture-missing", 1)
	response := performRequest(router, http.MethodDelete, unknown, "")
	require.Equal(t, http.StatusBadRequest, response.Code)
	response = performRequest(router, http.MethodDelete, testVolcengineAccessPath, "")
	require.Equalf(t, http.StatusNoContent, response.Code, "%s", response.Body)
	require.Empty(t, response.Body.String())
	credential, ok := manager.GetManagedAccountCredential("acct_test", "cred_test")
	require.True(t, ok)
	require.Equal(t, "fixture-api-key", credential.APIKey)
	require.Nil(t, credential.VolcengineAccessKey)
	response = performRequest(router, http.MethodPost, testVolcengineUsageRefreshPath, "")
	require.Equal(t, http.StatusNotFound, response.Code)
}

func TestManagedVolcengineRoutesRequireConfigurationManager(t *testing.T) {
	router := setupAutoManagedRouter(&AutoManagedDeps{})
	for _, test := range []struct{ method, path string }{
		{http.MethodPut, testVolcengineAccessPath},
		{http.MethodDelete, testVolcengineAccessPath},
		{http.MethodPost, testVolcengineUsageRefreshPath},
	} {
		response := performRequest(router, test.method, test.path, "")
		require.Equal(t, http.StatusServiceUnavailable, response.Code)
	}
}
