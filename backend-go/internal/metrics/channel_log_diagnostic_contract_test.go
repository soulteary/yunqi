package metrics

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/telemetry"
	"github.com/stretchr/testify/require"
)

func TestChannelLogDiagnosticsRetainEvictedAttemptAndClassifyTerminalSources(t *testing.T) {
	const bucket, firstID, credential = "endpoint-a", "request-evicted", "fixture-private-credential"
	logs := NewChannelLogStore()
	registry := telemetry.NewRegistry()
	app := httpbridge.NewApp()
	app.Use(registry.Middleware())
	app.Post("/v1/responses", func(c fiber.Ctx) error {
		diagnostic := telemetry.DiagnosticsFromContext(httpbridge.Request(c).Context())
		require.NotNil(t, diagnostic)
		now := time.Now()
		logs.Record(bucket, &ChannelLog{
			RequestID: firstID, Status: StatusConnecting, Timestamp: now, StartTime: now, InterfaceType: "responses",
			RequestSource: RequestSourceProxy, Diagnostics: diagnostic, KeyMask: credential,
		})
		for i := 0; i < maxChannelLogs; i++ {
			logs.Record(bucket, &ChannelLog{RequestID: fmt.Sprintf("filler-%d", i), Status: StatusCompleted, Timestamp: now})
		}
		state, matchedBucket := logs.Update(bucket, firstID, func(log *ChannelLog) {
			log.Status = StatusFailed
			log.StatusCode = 429
		})
		require.Equal(t, UpdateMissingEvicted, state)
		require.Equal(t, bucket, matchedBucket)
		for _, terminal := range []ChannelLog{
			{RequestID: "request-client", Status: StatusCancelled},
			{RequestID: "request-racing", Status: StatusRacingLost},
			{RequestID: "request-transport", Status: StatusFailed},
		} {
			terminal.Timestamp = now
			terminal.InterfaceType = "responses"
			terminal.RequestSource = RequestSourceProxy
			terminal.Diagnostics = diagnostic
			logs.Record(bucket, &terminal)
		}
		return c.SendStatus(http.StatusOK)
	})
	res := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	require.Equal(t, http.StatusOK, res.Code)
	diagnostic, ok := registry.LookupDiagnostic(res.Header().Get("X-Yunqi-Request-Id"))
	require.True(t, ok)
	require.Len(t, diagnostic.Attempts, 4)
	for i, source := range []string{"upstream", "client", "racing", "transport"} {
		require.Equal(t, source, diagnostic.Attempts[i].ErrorSource)
	}
	require.Equal(t, firstID, diagnostic.Attempts[0].AttemptID)
	require.Equal(t, StatusFailed, diagnostic.Attempts[0].Status)
	require.Equal(t, 429, diagnostic.Attempts[0].StatusCode)
	for _, present := range logs.Get(bucket) {
		require.NotEqual(t, firstID, present.RequestID)
	}
	raw, err := json.Marshal(diagnostic)
	require.NoError(t, err)
	require.NotContains(t, string(raw), credential)
}

func TestChannelLogMergedFilterSkipsEmptyDuplicateAndUnavailableEntries(t *testing.T) {
	store := NewChannelLogStore()
	now := time.Now()
	store.Record("primary", nil)
	store.Record("primary", &ChannelLog{RequestID: "hidden-pending", Status: StatusPending, Timestamp: now})
	store.Record("primary", &ChannelLog{RequestID: "first", Status: StatusCompleted, Timestamp: now.Add(-time.Second)})
	store.Record("secondary", &ChannelLog{RequestID: "latest", Status: StatusCompleted, Timestamp: now})
	store.Record("empty-bucket", nil)
	keys := []string{"", "empty-bucket", "primary", "primary", "unknown", "secondary"}
	merged := store.GetMergedFiltered(keys, func(log *ChannelLog) bool { return log.Status == StatusCompleted })
	require.Len(t, merged, 2)
	require.Equal(t, "latest", merged[0].RequestID)
	require.Equal(t, "first", merged[1].RequestID)
	merged[0].Status = StatusFailed
	require.Equal(t, StatusCompleted, store.Get("secondary")[0].Status)
	require.Empty(t, store.Get("empty-bucket"))
	require.Empty(t, store.GetMergedFiltered(keys, func(log *ChannelLog) bool { return log.Status == StatusFailed }))
	status, bucket := store.Update("primary", "", func(*ChannelLog) { t.Error("empty request ID changed a log") })
	require.Equal(t, UpdateMissingDeleted, status)
	require.Empty(t, bucket)
}
