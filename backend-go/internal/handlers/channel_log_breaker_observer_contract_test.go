package handlers

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestChannelLogRouteReturnsPersistedBreakerEvidenceUntilFreshLogsExist(t *testing.T) {
	const base, key, service = "https://breaker-observer.invalid", "fixture-breaker-key", "claude"
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	require.NoError(t, manager.AddUpstream(config.UpstreamConfig{
		ChannelUID: "fixture-breaker-channel", BaseURL: base, ServiceType: service, APIKeys: []string{key},
	}))
	store, err := metrics.NewSQLiteStore(&metrics.SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db")})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	metricKey := metrics.GenerateMetricsIdentityKey(base, key, service)
	opened, next := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	require.NoError(t, store.UpsertCircuitState(metrics.PersistentCircuitState{
		MetricsKey: metricKey, BaseURL: base, APIType: "messages", KeyMask: "fixture-mask", CircuitState: "open",
		CircuitOpenedAt: &opened, NextRetryAt: &next, ConsecutiveFailures: 4, BackoffLevel: 2,
	}))
	metricsManager := metrics.NewMetricsManagerWithPersistence(10, .5, store, "messages")
	t.Cleanup(metricsManager.Stop)
	logs := metrics.NewChannelLogStore()
	app := httpbridge.NewApp()
	app.Get("/channels/:id/logs", GetChannelLogs(logs, manager, scheduler.ChannelKindMessages, metricsManager))
	handler := httpbridge.Handler(app)
	for _, tt := range []struct {
		path   string
		status int
	}{
		{"/channels/not-a-number/logs", http.StatusBadRequest}, {"/channels/20/logs", http.StatusOK},
	} {
		res := requestObserverRoute(handler, http.MethodGet, tt.path)
		require.Equal(t, tt.status, res.Code, res.Body.String())
		require.NotContains(t, res.Body.String(), "breakerEvidence")
	}
	type response struct {
		ChannelIndex    int
		Logs            []*metrics.ChannelLog
		BreakerEvidence *metrics.BreakerEvidence
	}
	res := requestObserverRoute(handler, http.MethodGet, "/channels/0/logs")
	require.Equal(t, http.StatusOK, res.Code)
	var recovered response
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &recovered))
	require.NotNil(t, recovered.Logs)
	require.Empty(t, recovered.Logs)
	require.NotNil(t, recovered.BreakerEvidence)
	require.Equal(t, "open", recovered.BreakerEvidence.CircuitState)
	require.Equal(t, 2, recovered.BreakerEvidence.BackoffLevel)
	require.NotNil(t, recovered.BreakerEvidence.NextRetryAt)
	require.WithinDuration(t, next, *recovered.BreakerEvidence.NextRetryAt, time.Second)

	logs.Record(metricKey, &metrics.ChannelLog{RequestID: "fixture-new-log", Status: metrics.StatusCompleted, Timestamp: time.Now()})
	res = requestObserverRoute(handler, http.MethodGet, "/channels/0/logs")
	require.Equal(t, http.StatusOK, res.Code)
	var live response
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &live))
	require.Len(t, live.Logs, 1)
	require.Equal(t, "fixture-new-log", live.Logs[0].RequestID)
	require.Nil(t, live.BreakerEvidence)
}
