package config

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAutopilotRoutingSettingsNormalizeAndKeepScenarioOverrides(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[],"autopilot":{"scenario":{"mode":"daily_dev","overrides":{" HARD_PROBLEM ":{"minQualityTier":" HIGH ","effortFloor":" MEDIUM "},"unrecognized":{"minQualityTier":"low"}}}}}`)
	if err := cm.SetScenarioMode(" BACKGROUND "); err != nil {
		t.Fatal(err)
	}
	if err := cm.SetAutopilotRolloutPercent(35); err != nil {
		t.Fatal(err)
	}
	if err := cm.SetCostPreferenceMode(" QUALITY_FIRST "); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int{0, 101} {
		if err := cm.SetAutopilotRolloutPercent(invalid); err == nil {
			t.Fatalf("invalid rollout %d was accepted", invalid)
		}
	}
	raw, err := os.ReadFile(cm.configFile)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	assertRoutingSettings(t, stored.AutopilotRouting)
}

func assertRoutingSettings(t *testing.T, cfg AutopilotRoutingConfig) {
	t.Helper()
	if cfg.Scenario.Mode != "background" || cfg.RolloutPercent != 35 || cfg.CostPreference.Mode != "quality_first" {
		t.Fatalf("unexpected persisted routing settings: mode=%q rollout=%d cost=%q", cfg.Scenario.Mode, cfg.RolloutPercent, cfg.CostPreference.Mode)
	}
	override, ok := cfg.Scenario.Overrides["hard_problem"]
	if !ok || override.MinQualityTier != "high" || override.EffortFloor != "medium" || len(cfg.Scenario.Overrides) != 1 {
		t.Fatalf("scenario update changed normalized overrides: %+v", cfg.Scenario.Overrides)
	}
}

func TestAutopilotRoutingWriteFailuresKeepThePreviousSnapshot(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[],"autopilot":{"scenario":{"mode":"daily_dev"},"rolloutPercent":25}}`)
	cm.CloseWatcher()
	before := cm.GetConfig().AutopilotRouting
	held := cm.configFile + ".unavailable"
	if err := os.Rename(cm.configFile, held); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func() error{
		func() error { return cm.SetScenarioMode("background") },
		func() error { return cm.SetCostPreferenceMode("cost_first") },
		func() error { return cm.SetAutopilotRolloutPercent(75) },
		func() error { return cm.SetABTestEnabled(!before.ABTest.Enabled) },
	} {
		if err := change(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed routing mutation reported %v", err)
		}
	}
	got := cm.GetConfig().AutopilotRouting
	if got.Scenario.Mode != before.Scenario.Mode || got.RolloutPercent != before.RolloutPercent ||
		got.CostPreference.Mode != before.CostPreference.Mode || got.ABTest.Enabled != before.ABTest.Enabled {
		t.Fatalf("failed disk writes replaced active routing settings")
	}
}

func TestExchangeRateConfigMakesAnIndependentSnapshotAndCanClearQuotes(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[],"autopilot":{"costOptimization":{"exchangeRateSource":"manual"}}}`)
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	quotes := []ExchangeRateQuote{{SourceAmount: 1, SourceUnit: "USD", TargetAmount: 7, TargetUnit: "CNY", UpdatedAt: now}}
	snapshot := ExchangeRateSnapshot{Version: 5, USDUnitPrices: map[string]float64{"USD": 1, "CNY": 1.0 / 7}, BuiltAt: now}
	result, err := cm.ApplyExchangeRateUpdate(quotes, snapshot, false)
	if err != nil || result.Snapshot == nil || result.Version != 5 || len(result.Quotes) != 1 {
		t.Fatalf("exchange rate update was not committed: %+v, %v", result, err)
	}
	quotes[0].TargetAmount = 50
	snapshot.USDUnitPrices["CNY"] = 50
	active := cm.GetConfig().AutopilotRouting.CostOptimization
	if active.ExchangeRateSnapshot.USDUnitPrices["CNY"] != 1.0/7 || active.ExchangeRateQuotes[0].TargetAmount != 7 {
		t.Fatal("mutating inputs changed the committed exchange rate")
	}
	result, err = cm.ApplyExchangeRateUpdate(nil, ExchangeRateSnapshot{Version: 6, BuiltAt: now}, true)
	if err != nil || result.Version != 6 || len(result.Quotes) != 0 {
		t.Fatalf("explicit clear returned %+v, %v", result, err)
	}
	active = cm.GetConfig().AutopilotRouting.CostOptimization
	if !active.ExchangeRateQuotesConfigured || len(active.ExchangeRateQuotes) != 0 {
		t.Fatal("explicit empty quotes fell back to defaults")
	}
}

func TestExchangeRateDiskFailurePreservesTheLastCommittedVersion(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	cm.CloseWatcher()
	now := time.Now().UTC()
	quotes := []ExchangeRateQuote{{SourceAmount: 1, SourceUnit: "USD", TargetAmount: 7, TargetUnit: "CNY", UpdatedAt: now}}
	if _, err := cm.ApplyExchangeRateUpdate(quotes, ExchangeRateSnapshot{Version: 7, USDUnitPrices: map[string]float64{"CNY": 1.0 / 7}, BuiltAt: now}, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cm.configFile, cm.configFile+".unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err := cm.ApplyExchangeRateUpdate(nil, ExchangeRateSnapshot{Version: 8, BuiltAt: now}, true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed exchange rate commit returned %v", err)
	}
	active := cm.GetConfig().AutopilotRouting.CostOptimization
	if active.ExchangeRateSnapshot == nil || active.ExchangeRateSnapshot.Version != 7 || len(active.ExchangeRateQuotes) != 1 || active.ExchangeRateQuotes[0].TargetAmount != 7 {
		t.Fatalf("failed exchange rate write replaced the last valid snapshot: %+v", active.ExchangeRateSnapshot)
	}
}

func TestModelInventoryRevisionTracksApprovalAndDesktopTierChanges(t *testing.T) {
	cm := newImportManager(t)
	if revision := cm.ModelImportInventoryRevision(); revision != "" {
		t.Fatalf("ordinary upstream produced inventory revision %q", revision)
	}
	enableImport(t, cm, ModelImportPolicy{Enabled: true, StripPrefix: "provider/"})
	enabled := cm.ModelImportInventoryRevision()
	if enabled == "" {
		t.Fatal("enabled import policy did not invalidate model inventory")
	}
	review, err := cm.StageModelImport("import-channel", []ModelImportCandidate{{ID: "provider/fixture"}}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if revision := cm.ModelImportInventoryRevision(); revision != enabled {
		t.Fatalf("pending review changed inventory from %q to %q", enabled, revision)
	}
	if _, err := cm.ApproveModelImport("import-channel", review.ID, "test-admin", false, false); err != nil {
		t.Fatal(err)
	}
	approved := cm.ModelImportInventoryRevision()
	if approved == "" || approved == enabled {
		t.Fatal("approved models did not invalidate model inventory")
	}
	if _, err := cm.UpdateChatUpstream(0, UpstreamUpdate{ClaudeDesktopModelTiers: map[string]string{"fixture": "sonnet"}}); err != nil {
		t.Fatal(err)
	}
	if revision := cm.ModelImportInventoryRevision(); revision == "" || revision == approved || strings.TrimSpace(revision) != revision {
		t.Fatal("desktop display tiers did not change the approved inventory revision")
	}
}
