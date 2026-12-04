package metrics

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDeleteChannelMetricsIsolatesEndpointAndProtocol(t *testing.T) {
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 7})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	messages := NewMetricsManagerWithPersistence(10, 0.5, store, "messages")
	chat := NewMetricsManagerWithPersistence(10, 0.5, store, "chat")
	t.Cleanup(messages.Stop)
	t.Cleanup(chat.Stop)
	const primaryURL, siblingURL = "https://primary.invalid", "https://sibling.invalid"
	const key, otherKey, serviceType = "fixture-shared-key", "fixture-unrelated-key", "openai"
	for i := 0; i < 5; i++ {
		messages.RecordFailure(primaryURL, key, serviceType, "")
		chat.RecordFailure(primaryURL, key, serviceType, "")
	}
	messages.RecordSuccess(siblingURL, key, serviceType, "fixture-model")
	messages.RecordSuccess(primaryURL, otherKey, serviceType, "fixture-model")
	primary := messages.GetKeyMetrics(primaryURL, key, serviceType)
	require.NotNil(t, primary)
	require.Equal(t, CircuitStateOpen, primary.CircuitState)
	for _, apiType := range []string{"messages", "chat"} {
		states, err := store.LoadCircuitStates(apiType)
		require.NoError(t, err)
		require.Contains(t, states, primary.MetricsKey)
	}

	require.EqualValues(t, 5, messages.DeleteByMetricsKeys([]string{primary.MetricsKey}))
	require.Nil(t, messages.GetKeyMetrics(primaryURL, key, serviceType))
	require.NotNil(t, messages.GetKeyMetrics(siblingURL, key, serviceType))
	require.Equal(t, CircuitStateOpen, chat.GetKeyCircuitState(primaryURL, key, serviceType))
	messageStates, err := store.LoadCircuitStates("messages")
	require.NoError(t, err)
	require.NotContains(t, messageStates, primary.MetricsKey)
	chatStates, err := store.LoadCircuitStates("chat")
	require.NoError(t, err)
	require.Contains(t, chatStates, primary.MetricsKey)

	require.EqualValues(t, 1, messages.DeleteChannelMetrics([]string{siblingURL, siblingURL}, []string{key}, serviceType))
	require.Nil(t, messages.GetKeyMetrics(siblingURL, key, serviceType))
	require.NotNil(t, messages.GetKeyMetrics(primaryURL, otherKey, serviceType))
	messageRows, err := store.LoadRecords(time.Now().Add(-time.Hour), "messages")
	require.NoError(t, err)
	require.Len(t, messageRows, 1)
	require.Equal(t, messages.GetKeyMetrics(primaryURL, otherKey, serviceType).MetricsKey, messageRows[0].MetricsKey)
	chatRows, err := store.LoadRecords(time.Now().Add(-time.Hour), "chat")
	require.NoError(t, err)
	require.Len(t, chatRows, 5)
}

func TestResetKeyFailureStateKeepsHistoryUntilFullReset(t *testing.T) {
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	const baseURL, key, serviceType = "https://reset.invalid", "fixture-key", "openai"
	manager.RecordSuccess(baseURL, key, serviceType, "fixture-model")
	for i := 0; i < 5; i++ {
		manager.RecordFailure(baseURL, key, serviceType, "")
	}
	require.False(t, manager.IsKeyHealthy(baseURL, key, serviceType))
	require.False(t, manager.IsChannelHealthyWithKeys(baseURL, []string{key}, serviceType))
	manager.ResetKeyFailureState(baseURL, key, serviceType)
	breakerReset := manager.GetKeyMetrics(baseURL, key, serviceType)
	require.NotNil(t, breakerReset)
	require.Equal(t, CircuitStateClosed, breakerReset.CircuitState)
	require.Nil(t, breakerReset.CircuitBrokenAt)
	require.Nil(t, breakerReset.NextRetryAt)
	history := manager.GetAllTimeWindowStatsForKey(baseURL, key, serviceType)["1h"]
	require.EqualValues(t, 6, history.RequestCount)
	require.EqualValues(t, 5, history.FailureCount)
	manager.ResetKey(baseURL, key, serviceType)
	reset := manager.GetKeyMetrics(baseURL, key, serviceType)
	require.NotNil(t, reset)
	require.Zero(t, reset.RequestCount)
	require.Nil(t, reset.LastFailureAt)
	require.True(t, manager.IsKeyHealthy(baseURL, key, serviceType))
	require.True(t, manager.IsChannelHealthyWithKeys(baseURL, []string{key}, serviceType))
	require.Zero(t, manager.GetAllTimeWindowStatsForKey(baseURL, key, serviceType)["1h"].RequestCount)
}
