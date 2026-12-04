package handlers

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestCircuitSettingsRejectInvalidFieldsAndKeepLastDurableConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "circuit-settings.json")
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	handler := SetCircuitBreaker(manager)
	initial := manager.GetCircuitBreakerConfig()
	for _, tt := range []struct{ field, body string }{
		{"invalid body", `{`}, {"windowSize", `{"windowSize":2}`}, {"failureThreshold", `{"failureThreshold":1.1}`},
		{"consecutiveFailuresThreshold", `{"consecutiveFailuresThreshold":0}`}, {"streamFirstContentTimeoutMs", `{"streamFirstContentTimeoutMs":4999}`},
		{"streamInactivityTimeoutMs", `{"streamInactivityTimeoutMs":180001}`},
	} {
		t.Run(tt.field, func(t *testing.T) {
			response := performSettingsJSON(handler, http.MethodPut, tt.body)
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			require.Equal(t, initial, manager.GetCircuitBreakerConfig())
		})
	}
	const first = `{"windowSize":31,"failureThreshold":0.75,"consecutiveFailuresThreshold":9,"streamFirstContentTimeoutMs":5000}`
	response := performSettingsJSON(handler, http.MethodPut, first)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Success        bool
		CircuitBreaker config.CircuitBreakerConfig
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.True(t, body.Success)
	committed := manager.GetCircuitBreakerConfig()
	require.Equal(t, committed, body.CircuitBreaker)
	require.NotNil(t, committed.WindowSize)
	require.Equal(t, 31, *committed.WindowSize)

	previous := filepath.Join(filepath.Dir(path), "retained-settings.json")
	require.NoError(t, os.Rename(path, previous))
	require.NoError(t, os.Mkdir(path, 0700))
	response = performSettingsJSON(handler, http.MethodPut, `{"windowSize":59}`)
	require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	require.Equal(t, committed, manager.GetCircuitBreakerConfig())
	old, err := os.ReadFile(previous)
	require.NoError(t, err)
	require.Contains(t, string(old), `"windowSize": 31`)
}
