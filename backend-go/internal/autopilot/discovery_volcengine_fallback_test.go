package autopilot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
)

func TestVolcengineDiscoveryUsesCatalogWhenControlPlaneFails(t *testing.T) {
	const catalogURL = "https://ark.cn-beijing.volces.com/api/plan"
	manager, channel := discoveryVolcengineFixture(t, catalogURL)
	for _, step := range []struct {
		name, action string
	}{
		{name: "detect plan", action: "GetPersonalPlan"},
		{name: "fetch models", action: "ListArkAgentPlanModel"},
	} {
		t.Run(step.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				action := req.URL.Query().Get("Action")
				switch {
				case action == step.action:
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `{"ResponseMetadata":{"Error":{"Code":"FixtureDenied","Message":"fixture error"}}}`)
				case action == "GetPersonalPlan":
					var reqBody struct{ Plan string }
					if err := json.NewDecoder(req.Body).Decode(&reqBody); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if reqBody.Plan != "AgentPlan" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = fmt.Fprint(w, `{"Result":{"PlanType":"Large","Status":"Running"}}`)
				case action == "GetSeatInfo":
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected control plane request %s", action)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(upstream.Close)
			runner := NewAutoDiscoveryRunner(nil, nil)
			t.Cleanup(runner.Stop)
			runner.volcengineControlPlaneEndpoint = upstream.URL

			result := runner.discoverVolcenginePlanEndpoint(t.Context(), upstream.Client(), channel, catalogURL, "fixture-key", manager)
			if !result.ProtocolOk || result.ModelDiscoverySource != ModelDiscoverySourceBuiltinFallback ||
				len(result.Models) == 0 || !strings.Contains(result.ModelDiscoveryMessage, "FixtureDenied") {
				t.Fatalf("catalog fallback after %s = %+v", step.name, result)
			}
			withoutCatalog := runner.discoverVolcenginePlanEndpoint(t.Context(), upstream.Client(), channel, "https://upstream.example.test/api/plan", "fixture-key", manager)
			if withoutCatalog.ProtocolOk || len(withoutCatalog.Models) != 0 || !strings.Contains(withoutCatalog.ErrorMessage, "FixtureDenied") {
				t.Fatalf("unexpected fallback for unrelated host after %s = %+v", step.name, withoutCatalog)
			}
		})
	}
}

func discoveryVolcengineFixture(t *testing.T, baseURL string) (*config.ConfigManager, *config.UpstreamConfig) {
	t.Helper()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	data := fmt.Sprintf(`{
		"managedAccounts":[{"accountUid":"acct-fixture","providerId":"volcengine","name":"fixture","credentials":[{"credentialUid":"cred-fixture","apiKey":"fixture-key","volcengineAccessKey":{"accessKeyId":"fixture-id","secretAccessKey":"fixture-secret"}}]}],
		"upstream":[{"accountUid":"acct-fixture","channelUid":"ch-fixture","providerId":"volcengine","name":"fixture","serviceType":"claude","autoManaged":true,"baseUrl":%q,"apiKeyConfigs":[{"credentialUid":"cred-fixture","key":"fixture-key","baseUrl":%q}]}]
	}`, baseURL, baseURL)
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := config.NewConfigManager(configPath, filepath.Join(root, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	channels := manager.GetAccountChannels("acct-fixture")
	if len(channels) != 1 {
		t.Fatalf("fixture account channels = %d", len(channels))
	}
	return manager, &channels[0].Upstream
}
