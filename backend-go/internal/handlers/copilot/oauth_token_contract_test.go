package copilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestPollAccessTokenPreservesProviderOutcomes(t *testing.T) {
	cases := []struct {
		name, body, upstreamResponse string
		upstreamStatus, status       int
		want                         map[string]any
	}{
		{
			name: "waiting for authorization", body: `{"deviceCode":" fixture-device "}`,
			upstreamStatus: http.StatusOK, status: http.StatusOK,
			upstreamResponse: `{"error":"authorization_pending","error_description":"Waiting for approval"}`,
			want:             map[string]any{"error": "authorization_pending", "errorDescription": "Waiting for approval"},
		},
		{
			name: "authorized", body: `{"deviceCode":" fixture-device "}`,
			upstreamStatus: http.StatusOK, status: http.StatusOK,
			upstreamResponse: `{"access_token":"fixture-token","token_type":"bearer","scope":"read:user"}`,
			want:             map[string]any{"accessToken": "fixture-token", "tokenType": "bearer", "scope": "read:user"},
		},
		{
			name: "upstream unavailable", body: `{"deviceCode":" fixture-device "}`,
			upstreamStatus: http.StatusServiceUnavailable, status: http.StatusBadGateway,
			upstreamResponse: `{"message":"temporarily unavailable"}`,
			want:             map[string]any{"error": "status=503"},
		},
		{
			name: "blank device code", body: `{"deviceCode":" "}`, status: http.StatusBadRequest,
			want: map[string]any{"error": "deviceCode is required"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				calls.Add(1)
				var payload map[string]string
				err := json.NewDecoder(request.Body).Decode(&payload)
				if request.Method != http.MethodPost || request.URL.Path != "/token" || err != nil {
					t.Errorf("unexpected token request: method=%s path=%s err=%v", request.Method, request.URL.Path, err)
				}
				if payload["device_code"] != "fixture-device" || payload["grant_type"] != "urn:ietf:params:oauth:grant-type:device_code" {
					t.Errorf("token request payload = %+v", payload)
				}
				writeOAuthFixture(w, tc.upstreamStatus, tc.upstreamResponse)
			}))
			defer upstream.Close()
			withOAuthClient(t, upstream.Client(), upstream.URL+"/device", upstream.URL+"/token", upstream.URL+"/user")

			assertOAuthTokenResponse(t, PollAccessToken(), tc.body, tc.status, tc.want)
			assertOAuthUpstreamCalls(t, calls.Load(), tc.upstreamStatus)
		})
	}
}

func TestVerifyTokenReturnsUserOrValidationError(t *testing.T) {
	cases := []struct {
		name, body, upstreamResponse string
		upstreamStatus, status       int
		want                         map[string]any
	}{
		{
			name: "valid user", body: `{"accessToken":" fixture-token "}`,
			upstreamStatus: http.StatusOK, status: http.StatusOK,
			upstreamResponse: `{"login":"fixture-user","id":73,"avatar_url":"https://example.com/avatar","html_url":"https://example.com/user"}`,
			want: map[string]any{
				"login": "fixture-user", "id": float64(73),
				"avatarUrl": "https://example.com/avatar", "htmlUrl": "https://example.com/user",
			},
		},
		{
			name: "invalid user token", body: `{"accessToken":" fixture-token "}`,
			upstreamStatus: http.StatusUnauthorized, status: http.StatusBadRequest,
			upstreamResponse: `{"message":"Invalid token"}`,
			want:             map[string]any{"error": "status=401"},
		},
		{
			name: "malformed body", body: `{"accessToken":`, status: http.StatusBadRequest,
			want: map[string]any{"error": "accessToken is required"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				calls.Add(1)
				if request.Method != http.MethodGet || request.URL.Path != "/user" ||
					request.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Errorf("unexpected verify request: method=%s path=%s", request.Method, request.URL.Path)
				}
				writeOAuthFixture(w, tc.upstreamStatus, tc.upstreamResponse)
			}))
			defer upstream.Close()
			withOAuthClient(t, upstream.Client(), upstream.URL+"/device", upstream.URL+"/token", upstream.URL+"/user")

			assertOAuthTokenResponse(t, VerifyToken(), tc.body, tc.status, tc.want)
			assertOAuthUpstreamCalls(t, calls.Load(), tc.upstreamStatus)
		})
	}
}

func writeOAuthFixture(w http.ResponseWriter, status int, body string) {
	if status == 0 {
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func assertOAuthUpstreamCalls(t *testing.T, got int32, upstreamStatus int) {
	t.Helper()
	var want int32
	if upstreamStatus != 0 {
		want = 1
	}
	if got != want {
		t.Errorf("upstream calls = %d, want %d", got, want)
	}
}

func assertOAuthTokenResponse(t *testing.T, handler fiber.Handler, body string, status int, want map[string]any) {
	t.Helper()
	app := httpbridge.NewApp()
	app.Post("/oauth-test", handler)
	request := httptest.NewRequest(http.MethodPost, "/oauth-test", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("OAuth response status = %d, want %d, body %s", response.Code, status, response.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for field, expected := range want {
		if field == "error" {
			if message, ok := got[field].(string); !ok || !strings.Contains(message, expected.(string)) {
				t.Errorf("OAuth error = %q, want %q", message, expected)
			}
		} else if got[field] != expected {
			t.Errorf("OAuth field %s = %v, want %v", field, got[field], expected)
		}
	}
}
