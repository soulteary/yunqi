package autopilot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

const managedConsoleAccount = "acct_console_fixture"
const managedConsoleCredential = "cred_console_fixture"
const managedConsolePath = "/api/accounts/" + managedConsoleAccount + "/credentials/" + managedConsoleCredential + "/"
const mimoRefreshCookie = "api-platform_serviceToken=fixture-session; userId=42"
const mimoRefreshKey = "tp-fixture-original-key"
const compshareRefreshKey = "sk-cp-fixture-original-key"

func TestManagedMiMoConsoleRefreshPreservesCredentialOnMismatch(t *testing.T) {
	manager := newManagedConsoleConfig(t, "mimo", mimoRefreshKey, "https://token-plan-cn.xiaomimimo.com/anthropic")
	if err := manager.BindManagedAccountMiMoConsole(managedConsoleAccount, managedConsoleCredential, "", config.MiMoConsoleCredential{
		Cookie: mimoRefreshCookie, PlanCode: "previous-plan",
	}); err != nil {
		t.Fatal(err)
	}
	provider, mode := newMiMoRefreshProvider(t)
	router := httpbridge.Handler(setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager: manager, MiMoConsoleClient: &MiMoConsoleClient{HTTPClient: provider.Client(), BaseURL: provider.URL},
	}))
	path := managedConsolePath + "mimo-console-cookie"
	mode.Store(1)
	assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusBadRequest, "")
	mode.Store(2)
	assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusConflict, "mimo_cookie_key_mismatch")
	credential, ok := manager.GetManagedAccountCredential(managedConsoleAccount, managedConsoleCredential)
	if !ok || credential.APIKey != mimoRefreshKey || credential.MiMoConsole == nil || credential.MiMoConsole.PlanCode != "previous-plan" {
		t.Fatal("failed refresh changed the stored MiMo credential or plan")
	}
	mode.Store(0)
	body := assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusOK, "active-plan")
	assertManagedConsoleNoSecret(t, body, mimoRefreshKey, mimoRefreshCookie)
	credential, ok = manager.GetManagedAccountCredential(managedConsoleAccount, managedConsoleCredential)
	if !ok || credential.MiMoConsole == nil || credential.MiMoConsole.PlanCode != "active-plan" || credential.MiMoConsole.CurrentUsage.Used != 37 {
		t.Fatal("refresh did not save the new MiMo plan and usage")
	}
	assertManagedConsoleHTTP(t, router, http.MethodDelete, path, http.StatusNoContent, "")
	assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusNotFound, "")
	credential, _ = manager.GetManagedAccountCredential(managedConsoleAccount, managedConsoleCredential)
	if credential.MiMoConsole != nil || credential.APIKey != mimoRefreshKey {
		t.Fatal("clearing the MiMo session changed the inference key or retained the session")
	}
}

func TestManagedCompshareRefreshPersistsLimitsAcrossChannels(t *testing.T) {
	manager := newManagedConsoleConfig(t, "compshare", compshareRefreshKey, "https://api.compshare.cn/anthropic")
	if err := manager.BindManagedAccountCompshareConsole(managedConsoleAccount, managedConsoleCredential, config.CompshareConsoleCredential{
		Cookie: testCompshareCookie, PlanCode: "previous-plan", ConcurrencyLimit: 3,
	}); err != nil {
		t.Fatal(err)
	}
	provider, allowed := newCompshareRefreshProvider(t)
	router := httpbridge.Handler(setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager: manager, CompshareConsoleClient: &CompshareConsoleClient{HTTPClient: provider.Client(), BaseURL: provider.URL},
	}))
	path := managedConsolePath + "compshare-console-cookie"
	assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusBadRequest, "")
	assertCompshareRefreshConfig(t, manager, "previous-plan", 3)
	allowed.Store(true)
	body := assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusOK, "active-plan")
	assertManagedConsoleNoSecret(t, body, compshareRefreshKey, "test-session")
	assertCompshareRefreshConfig(t, manager, "active-plan", 10)
	assertManagedConsoleHTTP(t, router, http.MethodDelete, path, http.StatusNoContent, "")
	assertManagedConsoleHTTP(t, router, http.MethodPost, path+"/refresh", http.StatusNotFound, "")
	credential, _ := manager.GetManagedAccountCredential(managedConsoleAccount, managedConsoleCredential)
	if credential.CompshareConsole != nil || credential.APIKey != compshareRefreshKey {
		t.Fatal("clearing the Compshare session changed the inference key or retained the session")
	}
}

func TestManagedConsoleRoutesRejectMismatchedProviderAndMissingCredential(t *testing.T) {
	manager := newManagedConsoleConfig(t, "deepseek", "fixture-deepseek-key", "https://api.deepseek.com/anthropic")
	reject := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("account validation should run before contacting the provider, got %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(reject.Close)
	router := httpbridge.Handler(setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager:             manager,
		MiMoConsoleClient:      &MiMoConsoleClient{HTTPClient: reject.Client(), BaseURL: reject.URL},
		CompshareConsoleClient: &CompshareConsoleClient{HTTPClient: reject.Client(), BaseURL: reject.URL},
		KimiConsoleClient:      &KimiConsoleClient{HTTPClient: reject.Client(), BaseURL: reject.URL},
	}))
	for _, route := range []struct{ suffix, body, diagnostic string }{
		{"mimo-console-cookie", `{"cookie":"fixture-session"}`, "仅 MiMo"},
		{"compshare-console-cookie", `{"cookie":"fixture-session"}`, "仅优云智算"},
		{"kimi-console-token", `{"accessToken":"fixture-session"}`, "仅 Kimi"},
	} {
		t.Run(route.suffix, func(t *testing.T) {
			mismatch := invokeManagedConsoleHTTP(router, http.MethodPut, managedConsolePath+route.suffix, route.body)
			if mismatch.Code != http.StatusBadRequest || !strings.Contains(mismatch.Body.String(), route.diagnostic) {
				t.Errorf("provider mismatch returned %d %s", mismatch.Code, mismatch.Body)
			}
			missingPath := strings.Replace(managedConsolePath, managedConsoleCredential, "credential-missing", 1)
			missing := invokeManagedConsoleHTTP(router, http.MethodPut, missingPath+route.suffix, route.body)
			if missing.Code != http.StatusNotFound {
				t.Errorf("missing credential returned %d %s", missing.Code, missing.Body)
			}
		})
	}
}

func newManagedConsoleConfig(t *testing.T, provider, key, baseURL string) *config.ConfigManager {
	t.Helper()
	upstream := config.UpstreamConfig{AccountUID: managedConsoleAccount, ChannelUID: "ch_console_messages", ProviderID: provider,
		Name: provider, ServiceType: "claude", AutoManaged: true, Status: "active", BaseURL: baseURL,
		APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: managedConsoleCredential, BaseURL: baseURL}},
	}
	chat := upstream
	chat.ChannelUID = "ch_console_chat"
	chat.ServiceType = "openai"
	cfg := config.Config{
		ManagedAccounts: []config.ManagedAccountConfig{{AccountUID: managedConsoleAccount, ProviderID: provider,
			Credentials: []config.ManagedAccountCredential{{CredentialUID: managedConsoleCredential, APIKey: key}},
		}},
		Upstream: []config.UpstreamConfig{upstream}, ChatUpstream: []config.UpstreamConfig{chat},
	}
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	manager.CloseWatcher()
	return manager
}

func newMiMoRefreshProvider(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	mode := new(atomic.Int32)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != mimoRefreshCookie || mode.Load() == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/userProfile":
			_, _ = io.WriteString(w, `{"code":0,"data":{"userId":"42"}}`)
		case "/api/v1/tokenPlan/detail":
			_, _ = io.WriteString(w, `{"code":0,"data":{"planCode":"active-plan","planName":"Fixture plan","currentPeriodEnd":"2030-07-29 23:59:59"}}`)
		case "/api/v1/tokenPlan/usage":
			_, _ = io.WriteString(w, `{"code":0,"data":{"usage":{"percent":0.37,"items":[{"used":37,"limit":100}]}}}`)
		case "/api/v1/tokenPlan/apiKey/raw":
			key := mimoRefreshKey
			if mode.Load() == 2 {
				key = "tp-fixture-changed-key"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": key})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	return provider, mode
}

func newCompshareRefreshProvider(t *testing.T) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	allowed := new(atomic.Bool)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != testCompshareCookie || !allowed.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"RetCode":0,"UserPlans":[{"Code":"fixture-plan","PlanCode":"active-plan","PlanName":"Updated plan","Status":1,"LimitPerMonth":19000,"UsagePerMonth":3725,"ConcurrencyLimit":10,"Keys":[{"APIKey":%q}]}]}`, compshareRefreshKey)
	}))
	t.Cleanup(provider.Close)
	return provider, allowed
}

func assertCompshareRefreshConfig(t *testing.T, manager *config.ConfigManager, plan string, concurrent int) {
	t.Helper()
	credential, ok := manager.GetManagedAccountCredential(managedConsoleAccount, managedConsoleCredential)
	if !ok || credential.CompshareConsole == nil || credential.CompshareConsole.PlanCode != plan || credential.CompshareConsole.ConcurrencyLimit != int64(concurrent) {
		t.Fatalf("Compshare configuration did not retain plan %s and limit %d", plan, concurrent)
	}
	channels := manager.GetAccountChannels(managedConsoleAccount)
	if len(channels) != 2 {
		t.Fatalf("expected two linked channels, got %d", len(channels))
	}
	for _, channel := range channels {
		keys := channel.Upstream.APIKeyConfigs
		if len(keys) != 1 || keys[0].RateLimitMaxConcurrent != concurrent {
			t.Errorf("%s channel did not retain the plan concurrency limit %d", channel.Kind, concurrent)
		}
	}
}

func assertManagedConsoleHTTP(t *testing.T, router http.Handler, method, suffix string, status int, want string) string {
	t.Helper()
	response := invokeManagedConsoleHTTP(router, method, suffix, "")
	if response.Code != status || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("%s %s returned %d %s; want %d containing %q", method, suffix, response.Code, response.Body, status, want)
	}
	return response.Body.String()
}

func invokeManagedConsoleHTTP(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func assertManagedConsoleNoSecret(t *testing.T, body string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Error("console response exposed a fixture credential")
		}
	}
}
