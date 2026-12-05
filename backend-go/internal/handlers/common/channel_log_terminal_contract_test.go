package common

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestChannelLogCompletionRestoresEvictedAttemptsButNotDeletedChannels(t *testing.T) {
	const key = "fixture-ring"
	store := metrics.NewChannelLogStore()
	pending := CreatePendingLog(store, key, 0, "fixture", "fixture-model", "", "", "", "sk-fixture-key", "https://fixture.invalid", "Chat", "create", "", nil, "")
	require.NotEmpty(t, pending)
	for i := range 100 {
		store.Record(key, &metrics.ChannelLog{
			RequestID: fmt.Sprintf("fixture-occupied-%d", i), Status: metrics.StatusCompleted, Timestamp: time.Now(),
		})
	}
	for _, record := range store.Get(key) {
		require.NotEqual(t, pending, record.RequestID)
	}
	CompleteLog(store, key, pending, http.StatusBadGateway, false, "fixture upstream failed", true)
	record := store.Get(key)[0]
	require.Equal(t, pending, record.RequestID)
	require.Equal(t, http.StatusBadGateway, record.StatusCode)
	require.Equal(t, metrics.StatusFailed, record.Status)
	require.NotNil(t, record.CompletedAt)
	require.True(t, record.IsRetry)

	deleted := CreatePendingLog(store, key, 0, "fixture", "fixture-model", "", "", "", "sk-fixture-key", "https://fixture.invalid", "Chat", "create", "", nil, "")
	store.Remove([]string{key})
	CompleteLog(store, key, deleted, http.StatusOK, true, "", false)
	require.Empty(t, store.Get(key))
}

func TestChannelLogOptionDefaultsAndAttemptTransitions(t *testing.T) {
	const key = "fixture-attempt-transition"
	options := []ChannelLogOption{
		WithProxyKeyMask(""), WithChannelSelectionTrace(" ", " "), WithRequestCorrelationID(""),
		WithAutopilotTraceUID(""), WithEffortDecisionSource(""), WithMappingFailReason(""),
		WithEffortClampedByClient(false), WithRacingRole(""),
	}
	for _, apply := range options {
		require.NotPanics(t, func() { apply(nil) })
	}
	store := metrics.NewChannelLogStore()
	requestID := CreatePendingLog(store, key, 0, "fixture", "fixture-model", "", "", "", "sk-fixture-key", "https://fixture.invalid", "Chat", "create", "", nil, "", options...)
	require.NotEmpty(t, requestID)
	require.Equal(t, metrics.RequestSourceProxy, store.Get(key)[0].RequestSource)
	CompleteChannelLogWithRacingOutcome(store, key, requestID, nil)
	MarkChannelLogRacingLost(store, key, "")
	UpdateLogStatus(store, key, "", metrics.StatusStreaming)
	CompleteLog(store, key, "", http.StatusOK, true, "", false)
	require.Equal(t, metrics.StatusPending, store.Get(key)[0].Status)

	UpdateLogStatus(store, key, requestID, metrics.StatusStreaming)
	firstByte := store.Get(key)[0].FirstByteAt
	require.NotNil(t, firstByte)
	UpdateLogStatus(store, key, requestID, metrics.StatusStreaming)
	require.Equal(t, firstByte, store.Get(key)[0].FirstByteAt)
	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	require.NoError(t, SetChannelLogRacingWon(ctx))
	CompleteChannelLogWithRacingOutcome(store, key, requestID, ctx)
	require.Equal(t, metrics.RacingStatusWon, store.Get(key)[0].RacingStatus)
}

func TestChannelLogKeepsDiagnosticTruncationValidUTF8(t *testing.T) {
	manager := bodyLoggingTestManager(t)
	_, err := manager.UpdateBodyLogging("fixture", "", config.BodyLoggingSettings{ResponseBodies: true})
	require.NoError(t, err)
	const metricsKey = "fixture-truncated-unicode"
	store := metrics.NewChannelLogStore()
	diagnostic := strings.Repeat("界", 70)
	pending := CreatePendingLog(store, metricsKey, 0, "fixture", "fixture-model", "", "", "", "sk-fixture-key", "https://fixture.invalid", "Chat", "create", "", nil, "")
	CompleteLog(store, metricsKey, pending, http.StatusBadGateway, false, diagnostic, false)
	RecordChannelLogWithSource(store, metricsKey, 0, "fixture-model", "", http.StatusBadGateway, 12, false, "sk-fixture-key", "https://fixture.invalid", diagnostic, "Chat", false, metrics.RequestSourceProxy, "fixture")
	logs := store.Get(metricsKey)
	require.Len(t, logs, 2)
	for _, record := range logs {
		require.True(t, utf8.ValidString(record.ErrorInfo))
		require.Equal(t, strings.Repeat("界", 66), record.ErrorInfo)
		require.Equal(t, "fixture", record.ChannelName)
	}
}

func TestChannelLogNormalizesStreamFailureKindsAndValidatesSafeSummaries(t *testing.T) {
	manager := bodyLoggingTestManager(t)
	_, err := manager.UpdateBodyLogging("fixture", "", config.BodyLoggingSettings{})
	require.NoError(t, err)
	for _, test := range []struct{ input, prefix string }{
		{ErrEmptyStreamResponse.Error() + ": fixture-private-body-field", "空流响应"},
		{ErrEmptyNonStreamResponse.Error(), "空响应"},
		{ErrStreamFirstContentTimeout.Error(), "流式首内容超时"},
		{ErrStreamStalled.Error(), "流式断流"},
		{ErrStreamPostCommitStalled.Error(), "流式断流"},
		{ErrStreamRepetitionLoop.Error(), "模型输出无限重复"},
	} {
		normalized := normalizeChannelLogErrorInfo(test.input, http.StatusOK)
		require.True(t, strings.HasPrefix(normalized, test.prefix))
		require.NotContains(t, normalized, "fixture-private-body-field")
	}
	const safe = "status=502 type=invalid_request_error code=invalid_json param=input body=omitted"
	require.True(t, isMinimalErrorSummary(safe))
	require.Equal(t, safe, normalizeChannelLogErrorInfo(safe, http.StatusBadGateway))
	for _, malformed := range []string{
		"", "upstream_gateway_failure", "status=600", "status=502 invalid", "status=502 type=",
		"status=502 param=", "status=502 body=private", "status=502 extra=value",
	} {
		require.False(t, isMinimalErrorSummary(malformed), "%q", malformed)
	}
}
