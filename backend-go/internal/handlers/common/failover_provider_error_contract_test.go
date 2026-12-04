package common

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestCredentialBlacklistUsesStructuredProviderCode(t *testing.T) {
	for _, tc := range []struct {
		name, code, reason string
		status             int
	}{
		{name: "authentication code", code: "UNAUTHENTICATED", reason: "authentication_error", status: http.StatusUnauthorized},
		{name: "permission code", code: "SERVICE_DISABLED", reason: "permission_error", status: http.StatusForbidden},
		{name: "exhausted account credit", code: "API_KEY_QUOTA_EXHAUSTED", reason: "insufficient_balance", status: http.StatusTooManyRequests},
		{name: "ordinary request throttling", code: "RateLimitExceeded", status: http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"error":{"code":"` + tc.code + `","message":"fixture detail"}}`
			result := ShouldBlacklistKey(tc.status, []byte(body))
			assert.Equal(t, tc.reason != "", result.ShouldBlacklist)
			assert.Equal(t, tc.reason, result.Reason)
		})
	}
	assert.False(t, ShouldBlacklistKey(http.StatusForbidden, []byte(`{"error":{"details":[]}}`)).ShouldBlacklist)
}

func TestWrappedFailoverDetailsDistinguishCapacityAndRequestErrors(t *testing.T) {
	for _, tc := range []struct {
		body         string
		retry, quota bool
	}{
		{body: `{"code":"invalid_request","details":[{"reason":"RESOURCE_EXHAUSTED"}]}`},
		{body: `{"details":[{"message":"fixture server is temporarily unavailable"}]}`, retry: true},
		{body: `{"details":[{"message":"fixture rate limit exceeded"}]}`, retry: true, quota: true},
		{body: `{"details":[{"message":"fixture neutral status"}]}`},
	} {
		retry, quota := classifyByErrorMessage([]byte(tc.body), "Responses")
		assert.Equal(t, tc.retry, retry, tc.body)
		assert.Equal(t, tc.quota, quota, tc.body)
	}
	assert.True(t, IsUpstreamAccountPoolUnavailable([]byte(`{"error":{"upstream_error":{"code":"no_available_account"}}}`)))
	assert.True(t, IsUpstreamAccountRateLimited(http.StatusTooManyRequests, []byte(`{"code":"AccountRateLimitExceeded"}`)))
}

func TestProviderErrorSummaryTruncationPreservesUnicode(t *testing.T) {
	const character = "界"
	result := ShouldBlacklistKey(http.StatusPaymentRequired, []byte(strings.Repeat(character, 801)))
	assert.True(t, result.ShouldBlacklist)
	assert.True(t, utf8.ValidString(result.Message))
	assert.Equal(t, strings.Repeat(character, 800), result.Message)
	assert.Equal(t, character, truncateErrorSummary(character))
	assert.Equal(t, strings.Repeat(character, 4096)+"...(truncated)", truncateErrorSummary(strings.Repeat(character, 4097)))
}
