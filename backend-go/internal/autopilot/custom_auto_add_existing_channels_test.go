package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestCustomAutoAddMergesWithExistingManualProtocolChannel(t *testing.T) {
	for _, tc := range []struct {
		kind, service string
		add           func(*config.ConfigManager, config.UpstreamConfig, ...string) error
	}{
		{"messages", "claude", (*config.ConfigManager).AddUpstream},
		{"chat", "openai", (*config.ConfigManager).AddChatUpstream},
		{"responses", "openai", (*config.ConfigManager).AddResponsesUpstream},
		{"gemini", "gemini", (*config.ConfigManager).AddGeminiUpstream},
		{"images", "openai", (*config.ConfigManager).AddImagesUpstream},
		{"vectors", "openai", (*config.ConfigManager).AddVectorsUpstream},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			manager := customAutoAddEmptyManager(t)
			manager.CloseWatcher()
			upstream := config.UpstreamConfig{
				ChannelUID: "ch_fixture_existing_" + tc.kind,
				Name:       "existing-" + tc.kind, ServiceType: tc.service,
				BaseURL: "https://proxy.example.test", APIKeys: []string{"fixture-current"},
			}
			if err := tc.add(manager, upstream); err != nil {
				t.Fatal(err)
			}
			before := getChannelSlice(manager.GetConfig(), tc.kind)
			if len(before) != 1 || before[0].ChannelUID != upstream.ChannelUID {
				t.Fatalf("manual route fixture = %+v", before)
			}
			router := httpbridge.Handler(setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager, SkipChannelKeyVerify: true}))
			w := customAutoAddRequest(router, tc.kind, `{"baseUrls":["https://proxy.example.test"],"apiKeys":["fixture-current","fixture-new","fixture-new"]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("auto-add = HTTP %d, %s", w.Code, w.Body.String())
			}
			var reply AutoAddResponse
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if len(reply.Channels) != 1 || reply.Channels[0].ChannelKind != tc.kind || reply.ChannelUID != before[0].ChannelUID {
				t.Fatalf("response did not identify the unchanged route: %+v", reply)
			}
			after := getChannelSlice(manager.GetConfig(), tc.kind)
			if len(after) != 1 || after[0].ChannelUID != before[0].ChannelUID ||
				!slices.Equal(after[0].APIKeys, []string{"fixture-current", "fixture-new"}) {
				t.Fatalf("existing manual route was replaced or duplicated: %+v", after)
			}
		})
	}
}

func TestCustomAutoAddRejectsInvalidRoutesAndOutboundPolicy(t *testing.T) {
	manager := customAutoAddEmptyManager(t)
	router := httpbridge.Handler(setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager}))
	for _, tc := range []struct{ name, extra, want string }{
		{"unsupported kind", `"routes":[{"channelKind":"unsupported"}]`, "unsupported"},
		{"mixed media routes", `"routes":[{"channelKind":"chat"},{"channelKind":"images"}]`, "images"},
		{"invalid proxy mode", `"outboundNetwork":{"proxyMode":"unsupported"}`, "outboundNetwork"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"baseUrls":["https://proxy.example.test"],"apiKeys":["fixture"],` + tc.extra + "}"
			w := customAutoAddRequest(router, "chat", body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("auto-add = HTTP %d, %s", w.Code, w.Body.String())
			}
		})
	}
	cfg := manager.GetConfig()
	if len(cfg.ChatUpstream)+len(cfg.ResponsesUpstream)+len(cfg.ImagesUpstream) != 0 {
		t.Fatal("invalid custom add wrote configured routes")
	}
}

func customAutoAddEmptyManager(t *testing.T) *config.ConfigManager {
	t.Helper()
	directory := t.TempDir()
	configFile := filepath.Join(directory, "config.json")
	if err := os.WriteFile(configFile, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := config.NewConfigManager(configFile, filepath.Join(directory, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

func customAutoAddRequest(handler http.Handler, kind, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/"+kind+"/channels/auto-add", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}
