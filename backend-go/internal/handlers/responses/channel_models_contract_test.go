package responses

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

const catalogFixtureKey = "catalog-test-key"

func TestResponsesChannelModelsUsesSavedAndTemporaryProviderSettings(t *testing.T) {
	for _, tc := range []struct {
		name, provider, suffix string
		useTemporary           bool
		header, value          string
		requestAuth            string
	}{
		{"saved OpenAI", "openai", "", false, "Authorization", "Bearer " + catalogFixtureKey, ""},
		{"saved Claude override", "claude", "/v1", false, "Authorization", "Bearer " + catalogFixtureKey, "bearer"},
		{"temporary Claude", "claude", "", true, "X-Api-Key", catalogFixtureKey, ""},
		{"temporary Gemini", "gemini", "/v1beta", true, "X-Goog-Api-Key", catalogFixtureKey, ""},
		{"saved Gemini override", "gemini", "/v1beta", false, "X-Api-Key", catalogFixtureKey, "x-api-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.suffix
			if path == "" {
				path = "/v1"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertCatalogRequest(t, r, path+"/models", tc.header, tc.value, tc.provider == "claude")
				_, _ = io.WriteString(w, `{"data":[{"id":"provider-model","owned_by":"fixture"}]}`)
			}))
			t.Cleanup(server.Close)

			request := map[string]interface{}{
				"key": catalogFixtureKey, "authHeader": tc.requestAuth,
				"customHeaders":     map[string]string{"X-Catalog-Client": "contract-test"},
				"proxyPreferDirect": true, "insecureSkipVerify": false,
			}
			index := "0"
			var saved []config.UpstreamConfig
			if tc.useTemporary {
				request["baseUrl"] = server.URL + tc.suffix
				request["serviceType"] = tc.provider
				index = "999"
			} else {
				saved = []config.UpstreamConfig{{Name: "catalog-fixture", BaseURL: server.URL + tc.suffix, ServiceType: tc.provider}}
			}
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			app := newCatalogFixtureApp(t, saved)
			response := performCatalogFixtureRequest(app, index, string(payload))
			assertCatalogFixtureResult(t, response)
		})
	}
}

func assertCatalogRequest(t *testing.T, r *http.Request, path, keyHeader, credential string, claude bool) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != path {
		t.Errorf("catalog request = %s %s, want GET %s", r.Method, r.URL.Path, path)
	}
	if got := r.Header.Get(keyHeader); got != credential {
		t.Errorf("provider catalog credential header %s = %q", keyHeader, got)
	}
	if r.Header.Get("X-Catalog-Client") != "contract-test" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("catalog request omitted expected client or content headers: %v", r.Header)
	}
	if claude && r.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Errorf("Claude catalog request version = %q", r.Header.Get("Anthropic-Version"))
	}
}

func assertCatalogFixtureResult(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var response struct {
		StatusCode int `json:"statusCode"`
		Data       []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
		t.Fatalf("catalog response = %d %s, decode=%v", w.Code, w.Body.String(), err)
	}
	if response.StatusCode != http.StatusOK || len(response.Data) != 1 || response.Data[0].ID != "provider-model" || response.Data[0].OwnedBy != "fixture" {
		t.Fatalf("catalog metadata = %+v", response)
	}
}

func TestResponsesChannelModelsDistinguishesProviderAuthAndOtherErrors(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		upstreamStatus, response int
	}{
		{"provider auth", http.StatusUnauthorized, http.StatusBadRequest},
		{"provider rate limit", http.StatusTooManyRequests, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = `{"error":{"message":"catalog unavailable"}}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.upstreamStatus)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(server.Close)
			app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: server.URL, ServiceType: "openai"}})
			w := performCatalogFixtureRequest(app, "0", `{"key":"catalog-test-key"}`)
			if w.Code != tc.response || !strings.Contains(w.Body.String(), "catalog unavailable") {
				t.Fatalf("provider error response = %d %s", w.Code, w.Body.String())
			}
			if tc.upstreamStatus == http.StatusUnauthorized && !strings.Contains(w.Body.String(), `"statusCode":401`) {
				t.Errorf("provider authentication status was lost: %s", w.Body.String())
			}
		})
	}
}

func TestResponsesChannelModelsReturnsReadableErrorsForBadRequests(t *testing.T) {
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: "http://127.0.0.1", ServiceType: "openai"}})
	for _, tc := range []struct {
		name, id, body, want string
		status               int
	}{
		{"invalid ID", "not-a-number", "{}", "Invalid channel ID", http.StatusBadRequest},
		{"invalid JSON", "0", "{", "Invalid request body", http.StatusBadRequest},
		{"unknown channel", "42", "{}", "Channel not found", http.StatusNotFound},
		{"missing key", "0", "{}", "No API key provided", http.StatusBadRequest},
		{"invalid temporary URL", "0", `{"baseUrl":":bad-url","key":"catalog-test-key"}`, "baseUrl", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := performCatalogFixtureRequest(app, tc.id, tc.body)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("error response = %d %s, want %d and %q", w.Code, w.Body.String(), tc.status, tc.want)
			}
		})
	}
}

func TestResponsesChannelModelsHandlesUpstreamReadFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "512")
		_, _ = io.WriteString(w, "truncated catalog")
	}))
	t.Cleanup(server.Close)
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: server.URL, ServiceType: "openai"}})
	w := performCatalogFixtureRequest(app, "0", `{"key":"catalog-test-key"}`)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Failed to read response") {
		t.Fatalf("truncated provider catalog = %d %s", w.Code, w.Body.String())
	}
}

func newCatalogFixtureApp(t *testing.T, saved []config.UpstreamConfig) *fiber.App {
	t.Helper()
	app := httpbridge.NewApp()
	app.Post("/responses/channels/:id/models", GetChannelModels(setupResponsesConfigManager(t, saved)))
	return app
}

func performCatalogFixtureRequest(app *fiber.App, index, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/responses/channels/"+index+"/models", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(w, r)
	return w
}

func TestResponsesChannelModelsReportsProviderConnectionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("closed catalog upstream received %s %s", r.Method, r.URL)
	}))
	address := server.URL
	server.Close()
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: address, ServiceType: "openai"}})
	response := performCatalogFixtureRequest(app, "0", `{"key":"catalog-test-key"}`)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "Failed to fetch models") {
		t.Fatalf("closed catalog upstream = %d %s", response.Code, response.Body.String())
	}
}

func TestResponsesChannelModelsReportsEmptyCopilotCredentialBeforeFetching(t *testing.T) {
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: "http://127.0.0.1", ServiceType: "copilot"}})
	response := performCatalogFixtureRequest(app, "0", `{"key":" "}`)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "Failed to exchange Copilot token") {
		t.Fatalf("Copilot token error = %d %s", response.Code, response.Body.String())
	}
}
