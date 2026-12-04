package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLogicalSettingsMigrationCopiesLegacyValuesAndProjectsCurrentSettings(t *testing.T) {
	cost, payment, credit := 0.75, 5.0, 7.0
	const sharedTimeout = MinRequestTimeoutMs + 800
	legacy := UpstreamConfig{
		ChannelUID: "legacy-chat", CustomHeaders: map[string]string{"X-Fixture": "legacy"},
		CostMultiplier: &cost, ChannelPaymentAmount: &payment, ChannelCreditAmount: &credit,
		AutoBlacklistBalance: sharedBoolPtr(true), NormalizeMetadataUserID: sharedBoolPtr(false),
	}
	cfg := Config{
		ChatUpstream: []UpstreamConfig{
			legacy,
			{ChannelUID: "new-chat", RequestTimeoutMs: 500},
			{ChannelUID: "invalid", RequestTimeoutMs: 100},
		},
		ResponsesUpstream: []UpstreamConfig{{ChannelUID: "new-responses", RequestTimeoutMs: 400}},
		LogicalChannels: []LogicalChannel{
			{LogicalChannelUID: "orphan", Protocols: []LogicalChannelProtocol{{Kind: "chat", ChannelUID: "missing"}}},
			{LogicalChannelUID: "legacy", Protocols: []LogicalChannelProtocol{{Kind: "chat", ChannelUID: "legacy-chat"}}},
			{LogicalChannelUID: "new", Settings: &LogicalChannelSettings{RequestTimeoutMs: sharedTimeout}, Protocols: []LogicalChannelProtocol{
				{Kind: "chat", ChannelUID: "new-chat"}, {Kind: "responses", ChannelUID: "new-responses"}, {Kind: "vectors", ChannelUID: "missing"},
			}},
			{LogicalChannelUID: "invalid", Settings: &LogicalChannelSettings{
				OutboundNetwork: &OutboundNetworkConfig{ProxyMode: "unsupported"},
			}, Protocols: []LogicalChannelProtocol{{Kind: "chat", ChannelUID: "invalid"}}},
		},
	}
	if !syncLogicalChannelSettings(&cfg) {
		t.Fatal("settings migration reported no changes")
	}
	settings := cfg.LogicalChannels[1].Settings
	if settings == nil || !reflect.DeepEqual(*settings, logicalSettingsFromRoute(legacy)) || settings.CostMultiplier == &cost {
		t.Fatalf("legacy values were lost or aliased: %+v", settings)
	}
	if cfg.LogicalChannels[0].Settings != nil || cfg.ChatUpstream[1].RequestTimeoutMs != sharedTimeout ||
		cfg.ResponsesUpstream[0].RequestTimeoutMs != sharedTimeout || cfg.ChatUpstream[2].RequestTimeoutMs != 100 {
		t.Fatalf("shared timeouts = chat %d, responses %d, invalid %d; orphan settings = %+v",
			cfg.ChatUpstream[1].RequestTimeoutMs, cfg.ResponsesUpstream[0].RequestTimeoutMs,
			cfg.ChatUpstream[2].RequestTimeoutMs, cfg.LogicalChannels[0].Settings)
	}
	if syncLogicalChannelSettings(&cfg) {
		t.Fatal("repeated settings projection changed already synchronized routes")
	}
}

func TestConfigBackupPrunesOnlyAfterPublishingNewSnapshot(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "config.json")
	const contents = `{"origin":"fixture"}`
	if err := os.WriteFile(source, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(root, "backups")
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxBackups; i++ {
		path := filepath.Join(backup, fmt.Sprintf("config-2000-01-%02dT00-00-00.json", i+1))
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manager := &ConfigManager{configFile: source, backupDir: backup}
	manager.backupConfig()
	entries, err := os.ReadDir(backup)
	if err != nil || len(entries) != maxBackups {
		t.Fatalf("backup inventory = %v, %v", entries, err)
	}
	if entries[0].Name() == "config-2000-01-01T00-00-00.json" {
		t.Fatal("backup rotation retained the oldest generation")
	}
	newest := filepath.Join(backup, entries[len(entries)-1].Name())
	if data, err := os.ReadFile(newest); err != nil || string(data) != contents {
		t.Fatalf("new backup contents = %q, %v", data, err)
	}
}

func TestConfigStartupReportsWhenDefaultCannotBePublished(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "not-directory")
	if err := os.WriteFile(parent, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
	}{
		{"directory as file", root},
		{"file as parent", filepath.Join(parent, "config.json")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, err := NewConfigManager(tc.path, filepath.Join(root, "backups"))
			if manager != nil {
				_ = manager.Close()
				t.Fatal("unavailable configuration unexpectedly started")
			}
			if err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("configuration startup = %v", err)
			}
		})
	}
	if data, err := os.ReadFile(parent); err != nil || string(data) != "retained" {
		t.Fatalf("unavailable configuration path changed existing file: %q, %v", data, err)
	}
}
