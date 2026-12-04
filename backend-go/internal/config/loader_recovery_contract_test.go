package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigReloadRejectsBrokenNonAutopilotFieldsAndKeepsActiveRoutes(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[{"channelUid":"retained","baseUrl":"https://retained.invalid","apiKeys":["fixture-route-key"]}]}`)
	cm.CloseWatcher()
	for _, malformed := range []string{
		`{`,
		`{"upstream":{},"autopilot":{"mode":{}}}`,
		`{"upstream":{}}`,
		`{"upstreamModelCapabilities":{"fixture":{"pricing":{"inputCacheMissPrice":-1}}}}`,
	} {
		if err := os.WriteFile(cm.configFile, []byte(malformed), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cm.loadConfig(); err == nil {
			t.Fatalf("configuration loader accepted incompatible document %q", malformed)
		}
		current := cm.GetConfig()
		if len(current.Upstream) != 1 || current.Upstream[0].ChannelUID != "retained" {
			t.Fatal("rejected reload replaced the last valid route")
		}
		if raw, err := os.ReadFile(cm.configFile); err != nil || string(raw) != malformed {
			t.Fatalf("failed reload overwrote input needed for repair: %v", err)
		}
	}
}

func TestConfigManagerReportsAnUnreadableConfigLocation(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(original, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(original, "config.json")} {
		cm, err := NewConfigManager(path, "")
		if err == nil {
			defer cm.Close()
			t.Fatalf("unreadable config location %s became active", path)
		}
	}
	if raw, err := os.ReadFile(original); err != nil || string(raw) != "keep" {
		t.Fatalf("configuration recovery altered an unrelated file: %q, %v", raw, err)
	}
}

func TestLegacyCodexCompatibilityFieldsMigrateAcrossChannelKinds(t *testing.T) {
	initial := `{
		"upstream":[{"baseUrl":"https://messages.invalid","apiKeys":["fixture-messages"],"codexToolsCompat":true}],
		"chatUpstream":[{"baseUrl":"https://chat.invalid","apiKeys":["fixture-chat"],"stripCodexClientTools":true}],
		"responsesUpstream":[{"baseUrl":"https://responses.invalid","apiKeys":["fixture-responses"],"codexToolCompat":false,"codexToolsCompat":true}],
		"geminiUpstream":[{"baseUrl":"https://gemini.invalid","apiKeys":["fixture-gemini"],"stripCodexClientTools":false}],
		"imagesUpstream":[{"baseUrl":"https://images.invalid","apiKeys":["fixture-images"],"codexToolsCompat":false}],
		"vectorsUpstream":[{"baseUrl":"https://vectors.invalid","apiKeys":["fixture-vectors"],"codexToolsCompat":"invalid"}]
	}`
	cm := newTestConfigManager(t, initial)
	assertMigratedCodexCompatibility(t, cm.GetConfig())
	raw, err := os.ReadFile(cm.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"codexToolsCompat"`)) {
		t.Fatal("persisted config still uses the obsolete plural compatibility field")
	}
	reloaded, err := NewConfigManager(cm.configFile, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	assertMigratedCodexCompatibility(t, reloaded.GetConfig())
}

func assertMigratedCodexCompatibility(t *testing.T, cfg Config) {
	t.Helper()
	for _, tt := range []struct {
		name    string
		routes  []UpstreamConfig
		present bool
		want    bool
	}{
		{"messages", cfg.Upstream, true, true},
		{"chat", cfg.ChatUpstream, true, true},
		{"responses", cfg.ResponsesUpstream, true, false},
		{"gemini", cfg.GeminiUpstream, false, false},
		{"images", cfg.ImagesUpstream, true, false},
		{"vectors", cfg.VectorsUpstream, false, false},
	} {
		if len(tt.routes) != 1 {
			t.Fatalf("migration lost the %s route", tt.name)
		}
		route := tt.routes[0]
		if (route.CodexToolCompat != nil) != tt.present || route.IsCodexToolCompatEnabled() != tt.want {
			t.Fatalf("%s compatibility changed: present=%t enabled=%t", tt.name, route.CodexToolCompat != nil, route.IsCodexToolCompatEnabled())
		}
	}
}

func TestLegacyConfigBackfillsTheEndpointForSupportedServiceTypes(t *testing.T) {
	cm := newTestConfigManager(t, `{
		"upstream":[{"serviceType":"copilot","apiKeys":["fixture-copilot"]}],
		"imagesUpstream":[{"serviceType":"unsupported-legacy","baseUrl":"https://images.invalid","apiKeys":["fixture-images"]}],
		"vectorsUpstream":[{"serviceType":"unsupported-legacy","baseUrl":"https://vectors.invalid","apiKeys":["fixture-vectors"]}]
	}`)
	current := cm.GetConfig()
	if len(current.Upstream) != 1 || current.Upstream[0].ServiceType != "copilot" ||
		!strings.HasPrefix(current.Upstream[0].BaseURL, "https://") {
		t.Fatal("Copilot route did not receive its default HTTPS URL")
	}
	if len(current.ImagesUpstream) != 1 || current.ImagesUpstream[0].ServiceType != "openai" ||
		len(current.VectorsUpstream) != 1 || current.VectorsUpstream[0].ServiceType != "openai" {
		t.Fatal("legacy image or vector route retained an unsupported service type")
	}
	raw, err := os.ReadFile(cm.configFile)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.ChannelsV3) != 3 {
		t.Fatalf("service-type migration did not persist canonical channels: %v", err)
	}
}
