package common

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamUsagePatchPreservesKeepaliveAndExistingCacheBreakdown(t *testing.T) {
	event := strings.Join([]string{
		": keepalive", "data: {malformed",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":null,"cache_creation_input_tokens":9,"cache_read_input_tokens":64,"output_tokens":2}}}`,
	}, "\n")
	patched := PatchTokensInEvent(event, 80, 5, true, false, false)
	require.Contains(t, patched, ": keepalive\n")
	require.Contains(t, patched, "data: {malformed\n")
	usage := usageContractData(t, patched).Get("message.usage")
	require.JSONEq(t, `{"input_tokens":80,"output_tokens":5,"cache_creation_input_tokens":9,"cache_read_input_tokens":64}`, usage.Raw)
	require.Equal(t, 80, ExtractInputTokensFromEvent(patched))
}

func TestStreamDeltaUsageFillsMissingPayloadWithoutTouchingExistingUsage(t *testing.T) {
	missing := "event: message_delta\ndata: {malformed\n" + `data: {"type":"message_delta","usage":null}`
	patched := EnsureMessageDeltaUsage(missing, 23, 11)
	require.Contains(t, patched, "data: {malformed\n")
	require.JSONEq(t, `{"input_tokens":23,"output_tokens":11}`, usageContractData(t, patched).Get("usage").Raw)
	require.Equal(t, 23, ExtractInputTokensFromEvent(patched))

	present := `data: {"type":"message_delta","message":{"usage":{"input_tokens":0}},"usage":{"input_tokens":12,"output_tokens":0}}`
	patched = EnsureMessageDeltaUsage(present, 23, 11)
	require.JSONEq(t, `{"input_tokens":12,"output_tokens":0}`, usageContractData(t, patched).Get("usage").Raw)
	require.Equal(t, 12, ExtractInputTokensFromEvent(patched))
}

func TestStreamCredentialClassificationUsesStructuredAndFlatErrors(t *testing.T) {
	for _, tc := range []struct{ name, payload, reason, message string }{
		{"structured permission", `{"error":{"type":"permission_denied","message":"fixture unavailable"}}`, "permission_error", "fixture unavailable"},
		{"flat authentication", `{"error":"Invalid API key"}`, "authentication_error", "Invalid API key"},
		{"flat permission", `{"error":"Permission denied"}`, "permission_error", "Permission denied"},
		{"message authentication", `{"message":"Invalid API key"}`, "authentication_error", "Invalid API key"},
		{"message permission", `{"message":"Permission denied"}`, "permission_error", "Permission denied"},
		{"temporary failure", `{"error":{"type":"overloaded_error","message":"Fixture temporarily overloaded"}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := "event: error\ndata: {malformed\ndata: " + tc.payload
			reason, message := DetectStreamBlacklistError(event)
			require.Equal(t, tc.reason, reason)
			require.Equal(t, tc.message, message)
		})
	}
}
