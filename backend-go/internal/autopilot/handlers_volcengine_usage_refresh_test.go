package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

const testVolcengineUsageRefreshPath = "/api/accounts/acct_test/credentials/cred_test/volcengine-plan-usage/refresh"

type volcengineUsageRefreshResponse struct {
	Cached bool                          `json:"cached"`
	Error  string                        `json:"error"`
	Usage  *config.VolcenginePlanUsage   `json:"usage"`
	Plans  []config.VolcenginePlanBucket `json:"plans"`
}

func TestVolcengineUsageRefreshUsesCacheAndRefreshesMissingPrimaryBucket(t *testing.T) {
	var requests atomic.Int32
	var failPrimary atomic.Bool
	controlPlane := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		switch request.URL.Query().Get("Action") {
		case "GetAFPUsage":
			if failPrimary.Load() {
				http.Error(w, "fixture service unavailable", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"Result":{"AFPFiveHour":{"Quota":50,"Used":12.5,"ResetTime":1778806800000}}}`))
		case "GetCodingPlanUsage":
			_, _ = w.Write([]byte(`{"Result":{"QuotaUsage":[{"Level":"session","Percent":24,"ResetTimestamp":1782226478}]}}`))
		default:
			t.Errorf("unexpected Volcengine operation %q", request.URL.RawQuery)
			http.Error(w, "unsupported test operation", http.StatusBadRequest)
		}
	}))
	defer controlPlane.Close()
	manager := newVolcengineUsageFixture(t)
	runner := &AutoDiscoveryRunner{client: controlPlane.Client(), volcengineControlPlaneEndpoint: controlPlane.URL}
	router := setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager, Runner: runner})

	cached := requestVolcengineUsage(t, httpbridge.Handler(router), "", http.StatusOK)
	if !cached.Cached || requests.Load() != 0 {
		t.Errorf("cached=%t upstream requests=%d, want cache hit without upstream traffic", cached.Cached, requests.Load())
	}
	assertVolcenginePrimaryUsage(t, cached.Usage, 4)

	fresh := requestVolcengineUsage(t, httpbridge.Handler(router), "?force=TRUE", http.StatusOK)
	if fresh.Cached || requests.Load() != 2 {
		t.Errorf("cached=%t upstream requests=%d, want secondary refresh and primary fallback", fresh.Cached, requests.Load())
	}
	assertVolcenginePrimaryUsage(t, fresh.Usage, 12.5)
	assertVolcengineCodingUsage(t, fresh.Plans)
	credential, ok := manager.GetManagedAccountCredential("acct_test", "cred_test")
	if !ok || credential.VolcengineAccessKey == nil {
		t.Fatal("managed credential missing after refresh")
	}
	assertVolcenginePrimaryUsage(t, credential.VolcengineAccessKey.Usage, 12.5)
	assertVolcengineCodingUsage(t, credential.VolcengineAccessKey.Plans)

	failPrimary.Store(true)
	failed := requestVolcengineUsage(t, httpbridge.Handler(router), "?force=true", http.StatusBadRequest)
	if failed.Usage == nil || failed.Error == "" || failed.Usage.Error != failed.Error || requests.Load() != 4 {
		t.Errorf("failed refresh = %+v, upstream requests=%d", failed, requests.Load())
	}
}

func newVolcengineUsageFixture(t *testing.T) *config.ConfigManager {
	t.Helper()
	const baseURL = "https://ark.cn-beijing.volces.com/api/plan"
	manager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{{
			AccountUID: "acct_test", ChannelUID: "ch_test", BaseURL: baseURL,
			ServiceType: "claude", ProviderID: "volcengine", AutoManaged: true,
			APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: "cred_test", BaseURL: baseURL}},
		}},
		ManagedAccounts: []config.ManagedAccountConfig{{
			AccountUID: "acct_test", Name: "volcengine", ProviderID: "volcengine",
			Credentials: []config.ManagedAccountCredential{{
				CredentialUID: "cred_test", APIKey: "fixture-api-key",
				VolcengineAccessKey: &config.VolcengineAccessKeyPair{
					AccessKeyID: "fixture-access-id", SecretAccessKey: "fixture-access-secret", Plan: volcenginePlanAgent,
					Usage: &config.VolcenginePlanUsage{
						FetchedAt: time.Now(),
						FiveHour:  &config.VolcenginePlanUsageWindow{Quota: 50, Used: 4},
					},
					Plans: []config.VolcenginePlanBucket{{Product: volcenginePlanCoding, Edition: volcengineEditionPersonal}},
				},
			}},
		}},
	})
	t.Cleanup(cleanup)
	return manager
}

func requestVolcengineUsage(t *testing.T, handler http.Handler, query string, status int) volcengineUsageRefreshResponse {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, testVolcengineUsageRefreshPath+query, nil))
	if response.Code != status {
		t.Fatalf("refresh status=%d, want %d: %s", response.Code, status, response.Body)
	}
	if strings.Contains(response.Body.String(), "fixture-access-secret") {
		t.Error("usage refresh returned the credential secret")
	}
	var result volcengineUsageRefreshResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertVolcenginePrimaryUsage(t *testing.T, usage *config.VolcenginePlanUsage, used float64) {
	t.Helper()
	if usage == nil || usage.FiveHour == nil || usage.FiveHour.Used != used || usage.FiveHour.Quota != 50 {
		t.Errorf("primary usage = %+v, want %g used and 50 quota", usage, used)
	}
}

func assertVolcengineCodingUsage(t *testing.T, plans []config.VolcenginePlanBucket) {
	t.Helper()
	if len(plans) != 1 || plans[0].Product != volcenginePlanCoding || plans[0].Usage == nil {
		t.Fatalf("plan buckets = %+v, want the coding plan usage snapshot", plans)
	}
	window := plans[0].Usage.FiveHour
	if window == nil || window.UsedPercent == nil || *window.UsedPercent != 24 {
		t.Errorf("coding plan quota window = %+v, want 24 percent used", window)
	}
}
