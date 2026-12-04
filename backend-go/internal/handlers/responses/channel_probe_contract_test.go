package responses

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

const probeFixtureKey = "deterministic-catalog-key"

func TestResponsesProbeUsesProtocolEndpointAndFirstCredential(t *testing.T) {
	for _, tc := range []struct {
		name, service, auth, method, path, keyHeader, credential string
	}{
		{"OpenAI", "openai", "", http.MethodGet, "/v1/models", "Authorization", "Bearer " + probeFixtureKey},
		{"Claude", "claude", "", http.MethodOptions, "/v1/messages", "X-Api-Key", probeFixtureKey},
		{"Claude bearer", "claude", "bearer", http.MethodOptions, "/v1/messages", "Authorization", "Bearer " + probeFixtureKey},
		{"Gemini", "gemini", "", http.MethodGet, "/v1beta/models", "X-Goog-Api-Key", probeFixtureKey},
		{"Gemini custom key mode", "gemini", "x-api-key", http.MethodGet, "/v1beta/models", "X-Api-Key", probeFixtureKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := buildPingRequest(config.UpstreamConfig{
				ServiceType: tc.service, AuthHeader: tc.auth, APIKeys: []string{probeFixtureKey, "second-key"},
			}, "https://provider.example.invalid")
			if err != nil {
				t.Fatal(err)
			}
			if req.Method != tc.method || req.URL.Path != tc.path || req.Header.Get(tc.keyHeader) != tc.credential {
				t.Fatalf("probe = %s %s, credential header=%q", req.Method, req.URL, req.Header.Get(tc.keyHeader))
			}
			if tc.service == "claude" && req.Header.Get("Anthropic-Version") != "2023-06-01" {
				t.Fatalf("Claude probe version = %q", req.Header.Get("Anthropic-Version"))
			}
		})
	}
}

func TestResponsesProbeRejectsMissingCopilotCredentialsWithoutNetwork(t *testing.T) {
	for _, keys := range [][]string{nil, {" "}} {
		req, err := buildPingRequest(config.UpstreamConfig{ServiceType: "copilot", APIKeys: keys}, "https://provider.example.invalid")
		if req != nil || err == nil {
			t.Fatalf("empty Copilot credential produced request=%v, error=%v", req, err)
		}
	}
}

func TestResponsesProbeReportsChannelErrorsAndReachability(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodOptions || r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != probeFixtureKey {
			t.Errorf("Claude probe reached upstream with unexpected request: %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	manager := setupResponsesConfigManager(t, []config.UpstreamConfig{
		{BaseURL: server.URL, ServiceType: "claude", APIKeys: []string{probeFixtureKey}},
	})
	app := httpbridge.NewApp()
	app.Get("/responses/channels/:id/ping", PingChannel(manager))
	for _, tc := range []struct {
		id, message string
		status      int
	}{
		{"bad-id", "Invalid channel ID", http.StatusBadRequest},
		{"4", "Channel not found", http.StatusNotFound},
		{"0", "", http.StatusOK},
	} {
		t.Run(tc.id, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/responses/channels/"+tc.id+"/ping", nil))
			if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.message) {
				t.Fatalf("probe response = %d %s, want %d %q", recorder.Code, recorder.Body.String(), tc.status, tc.message)
			}
			if tc.status == http.StatusOK {
				var result struct {
					Success bool   `json:"success"`
					Status  string `json:"status"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Success || result.Status != "healthy" {
					t.Fatalf("successful upstream probe = %+v, %v", result, err)
				}
			}
		})
	}
}

func TestResponsesCopilotDiagnosisValidatesChannelAndCredentials(t *testing.T) {
	manager := setupResponsesConfigManager(t, []config.UpstreamConfig{
		{BaseURL: "https://provider.example.invalid", ServiceType: "openai"},
		{BaseURL: "https://provider.example.invalid", ServiceType: "copilot"},
	})
	app := httpbridge.NewApp()
	app.Post("/responses/channels/:id/diagnose", DiagnoseCopilotChannel(manager))
	for _, tc := range []struct {
		id, want string
		status   int
	}{
		{"bad-id", "Invalid channel ID", http.StatusBadRequest},
		{"3", "Channel not found", http.StatusNotFound},
		{"0", "Channel is not a copilot channel", http.StatusBadRequest},
		{"1", "No access token provided", http.StatusBadRequest},
	} {
		t.Run(tc.id, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/responses/channels/"+tc.id+"/diagnose", strings.NewReader(`{"accessToken":" "}`))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(recorder, req)
			if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.want) {
				t.Fatalf("diagnosis = %d %s, want %d %q", recorder.Code, recorder.Body.String(), tc.status, tc.want)
			}
		})
	}
}
