package autopilot

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

const routingSettingsPath = "/api/smart-routing/config"

func TestRoutingSettingsExposePersistedValuesAndKillSwitch(t *testing.T) {
	t.Setenv("AUTOPILOT_KILL_SWITCH", "yes")
	configPath := filepath.Join(t.TempDir(), "config.json")
	backups := t.TempDir()
	require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0o600))
	manager, err := config.NewConfigManager(configPath, backups)
	require.NoError(t, err)
	t.Cleanup(func() { manager.Close() })
	manager.CloseWatcher()
	app := setupRoutingConfigRouter(&RoutingConfigDeps{CfgManager: manager})

	response := performJSONRequest(t, app, http.MethodPut, routingSettingsPath, map[string]any{
		"costPreference": "COST_FIRST",
		"scenario":       " HARD_PROBLEM ",
		"racingEnabled":  false,
	})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var updated RoutingConfigResponse
	decodeJSONResponse(t, response, &updated)
	require.True(t, updated.KillSwitchActive)
	require.Equal(t, "cost_first", updated.CostPreference)
	require.Equal(t, "hard_problem", updated.Scenario)
	require.False(t, updated.RacingEnabled)
	require.Len(t, updated.ScenarioPresets, 4)

	t.Setenv("AUTOPILOT_KILL_SWITCH", "")
	reopened, err := config.NewConfigManager(configPath, backups)
	require.NoError(t, err)
	t.Cleanup(func() { reopened.Close() })
	reopened.CloseWatcher()
	get := performRawRequest(setupRoutingConfigRouter(&RoutingConfigDeps{CfgManager: reopened}), http.MethodGet, routingSettingsPath, nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	var saved RoutingConfigResponse
	decodeJSONResponse(t, get, &saved)
	updated.KillSwitchActive = false
	require.Equal(t, updated, saved)
}

func TestRoutingSettingsRejectInvalidRequestsBeforePersistence(t *testing.T) {
	manager := newTestConfigManager(t, config.Config{})
	manager.CloseWatcher()
	app := setupRoutingConfigRouter(&RoutingConfigDeps{CfgManager: manager})
	before := manager.GetAutopilotRouting()
	for _, tc := range []struct {
		name, payload, errorText string
	}{
		{"malformed JSON", "{", "请求体"},
		{"unknown cost mode", "{\"costPreference\":\"fastest\"}", "costPreference"},
		{"unknown scenario", "{\"scenario\":\"unlisted\"}", "scenario"},
		{"empty update", "{}", "至少需要"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := performRawRequest(app, http.MethodPut, routingSettingsPath, []byte(tc.payload))
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			var body map[string]string
			decodeJSONResponse(t, response, &body)
			require.Contains(t, body["error"], tc.errorText)
			require.Equal(t, before, manager.GetAutopilotRouting())
		})
	}
}

func TestRoutingSettingsReportPersistenceFailures(t *testing.T) {
	for _, tc := range []struct {
		name, payload, errorText string
	}{
		{"cost preference", "{\"costPreference\":\"cost_first\"}", "价格偏向"},
		{"scenario", "{\"scenario\":\"hard_problem\"}", "场景预设"},
		{"racing", "{\"racingEnabled\":false}", "竞速配置"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0o600))
			manager, err := config.NewConfigManager(configPath, filepath.Join(dir, "backups"))
			require.NoError(t, err)
			t.Cleanup(func() { manager.Close() })
			manager.CloseWatcher()
			require.NoError(t, os.Rename(configPath, configPath+".prior"))
			prior, err := os.ReadFile(configPath + ".prior")
			require.NoError(t, err)
			require.NoError(t, os.Mkdir(configPath, 0o700))
			app := setupRoutingConfigRouter(&RoutingConfigDeps{CfgManager: manager})
			response := performRawRequest(app, http.MethodPut, routingSettingsPath, []byte(tc.payload))
			require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
			var body map[string]string
			decodeJSONResponse(t, response, &body)
			require.Contains(t, body["error"], tc.errorText)
			saved, err := os.ReadFile(configPath + ".prior")
			require.NoError(t, err)
			require.Equal(t, prior, saved)
		})
	}
}

func TestTaskTemplateAPISurfacesStorageFailures(t *testing.T) {
	for _, tc := range []struct {
		name, method, suffix, payload, errorText string
	}{
		{"create", http.MethodPost, "", "{\"name\":\"New\",\"outputMode\":\"summarize\",\"promptTemplate\":\"Summarize {{original_content}}\"}", "创建失败"},
		{"update", http.MethodPut, "/prior", "{\"name\":\"Changed\"}", "更新失败"},
		{"delete", http.MethodDelete, "/prior", "", "删除失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestTemplateStore(t)
			require.NoError(t, store.Upsert(&LocalTaskTemplate{
				TemplateID: "prior", Name: "Prior", OutputMode: OutputModeSummarize,
				PromptTemplate: "Summarize {{original_content}}",
			}))
			require.NoError(t, store.db.Close())
			app := httpbridge.NewApp()
			RegisterTaskTemplateRoutes(app.Group("/api"), store)
			response := performRawRequest(app, tc.method, "/api/task-templates"+tc.suffix, []byte(tc.payload))
			require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
			var body map[string]string
			decodeJSONResponse(t, response, &body)
			require.Contains(t, body["error"], tc.errorText)
		})
	}
}

func TestTaskTemplateStoreReloadKeepsValidRows(t *testing.T) {
	store := newTestTemplateStore(t)
	template := &LocalTaskTemplate{
		TemplateID: "valid", Name: "Summary", OutputMode: OutputModeSummarize,
		PromptTemplate: "Summary: {{original_content}}", Enabled: true,
	}
	require.NoError(t, store.Upsert(template))
	_, err := store.db.Exec(
		"INSERT INTO autopilot_local_task_templates (template_id, profile_json, updated_at) VALUES (?, ?, ?)",
		"corrupt", "{", "2026-01-01T00:00:00Z",
	)
	require.NoError(t, err)
	reopened, err := NewLocalTaskTemplateStoreWithDB(store.db)
	require.NoError(t, err)
	require.Len(t, reopened.ListAll(), 1)
	require.Nil(t, reopened.Get("corrupt"))
	require.Equal(t, "Summary: the original", reopened.FindBestPrompt("worker", "coding", "the original"))
}
