package common

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/httpclient"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/tidwall/gjson"
)

func TestFailoverClassifierReadsWrappedProviderDetails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		wantRetry bool
		wantQuota bool
	}{
		{
			name:      "top-level quota detail after irrelevant entry",
			body:      `{"details":["provider metadata",{"reason":"RESOURCE_EXHAUSTED"}]}`,
			wantRetry: true, wantQuota: true,
		},
		{
			name:      "nested status code",
			body:      `{"error":{"upstream_error":{"status":"RESOURCE_EXHAUSTED"}}}`,
			wantRetry: true, wantQuota: true,
		},
		{
			name:      "nested quota reason",
			body:      `{"error":{"upstream_error":{"details":[{"reason":"RATE_LIMIT_EXCEEDED"}]}}}`,
			wantRetry: true, wantQuota: true,
		},
		{
			name:      "top-level temporary error type",
			body:      `{"type":"overloaded_error"}`,
			wantRetry: true,
		},
		{
			name: "wrapped request rejection",
			body: `{"error":{"upstream_error":{"code":"invalid_request"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, quota := classifyByErrorMessage([]byte(tc.body), "Responses")
			assert.Equal(t, tc.wantRetry, retry)
			assert.Equal(t, tc.wantQuota, quota)
		})
	}
}

func TestResponsesToolShapeFailureRetainsProtocolSpecificRetry(t *testing.T) {
	body := []byte(`{"error":{"type":"schema_validation_error","upstream_error":{"message":"Unknown tool structure","param":"tools[0].tools"}}}`)
	retry, quota := ShouldRetryWithNextKey(http.StatusBadRequest, body, "Responses")
	assert.True(t, retry)
	assert.False(t, quota)

	retry, quota = ShouldRetryWithNextKey(http.StatusBadRequest, body, "Chat")
	assert.False(t, retry)
	assert.False(t, quota)
}

func TestFinalKeyFailureKeepsLocalAdmissionAndEgressStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"local quota", entrybudget.ErrQuota, http.StatusTooManyRequests, "entry_budget_exceeded"},
		{"local egress", &httpclient.EgressError{Stage: "interface", Err: errors.New("fixture interface unavailable")}, http.StatusServiceUnavailable, "network_egress_unavailable"},
		{"unclassified upstream", errors.New("fixture upstream terminal failure"), http.StatusServiceUnavailable, "service_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(rec)
			HandleAllKeysFailed(c, nil, fmt.Errorf("attempt failed: %w", tc.err), "Messages")
			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.code, gjson.Get(rec.Body.String(), "error.type").String())
			assert.NotContains(t, rec.Body.String(), "fixture interface")
			assert.NotContains(t, rec.Body.String(), "fixture upstream")
		})
	}
}

func TestEgressErrorResponderRequiresTypedLocalError(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	assert.False(t, RespondNetworkEgressError(c, errors.New("network_egress_unavailable")))
	assert.False(t, httpbridge.Writer(c).Written())

	egress := &httpclient.EgressError{Stage: "config", Err: errors.New("fixture local policy")}
	assert.True(t, RespondNetworkEgressError(c, fmt.Errorf("policy check failed: %w", egress)))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "network_egress_unavailable", gjson.Get(rec.Body.String(), "error.type").String())
	assert.NotContains(t, rec.Body.String(), "fixture local policy")
}

func TestContextCapacityFailureUsesClientErrorWhenWindowIsUnknown(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	capacity := &scheduler.ContextCapacityError{InputTokens: 30, TotalBudget: 20}
	HandleAllChannelsFailed(c, nil, capacity, "Responses")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "context_length_exceeded", gjson.Get(rec.Body.String(), "error.code").String())
	assert.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "0 in the completion")
}
