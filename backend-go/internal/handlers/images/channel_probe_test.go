package images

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
	"github.com/stretchr/testify/require"
)

func imageProbeResponse(app *fiber.App, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	writer := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(writer, req)
	return writer
}

func TestImageChannelModelsPreservesUpstreamStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/v2/models":
			if r.Header.Get("X-API-Key") == "fixture-key" {
				_, _ = io.WriteString(w, `{"data":[{"id":"image-model"}]}`)
				return
			}
		case "/catalog/models":
			if r.Header.Get("Authorization") == "Bearer temporary-key" && r.Header.Get("X-Probe") == "draft" {
				_, _ = io.WriteString(w, `{"data":[{"id":"draft-model"}]}`)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid fixture credential"}`)
	}))
	t.Cleanup(upstream.Close)
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	require.NoError(t, manager.AddImagesUpstream(config.UpstreamConfig{
		BaseURL: upstream.URL + "/v2/", ServiceType: "openai", AuthHeader: "x-api-key",
		APIKeys: []string{"fixture-key"},
	}))
	app := httpbridge.NewApp()
	app.Post("/channels/:id/models", GetChannelModels(manager))

	for _, tt := range []struct {
		name, id, body string
		wantStatus     int
		wantUpstream   int
		wantModel      string
	}{
		{"saved channel", "0", `{"key":"fixture-key"}`, http.StatusOK, http.StatusOK, "image-model"},
		{"upstream rejects key", "0", `{"key":"wrong-key"}`, http.StatusBadRequest, http.StatusUnauthorized, ""},
		{"temporary channel", "9", `{"key":"temporary-key","baseUrl":"` + upstream.URL + `/catalog#","authHeader":"bearer","customHeaders":{"X-Probe":"draft"}}`, http.StatusOK, http.StatusOK, "draft-model"},
		{"invalid index", "invalid", `{"key":"fixture-key"}`, http.StatusBadRequest, 0, ""},
		{"missing channel", "9", `{"key":"fixture-key"}`, http.StatusNotFound, 0, ""},
		{"missing key", "0", `{}`, http.StatusBadRequest, 0, ""},
		{"malformed payload", "0", `{"key":`, http.StatusBadRequest, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := imageProbeResponse(app, http.MethodPost, "/channels/"+tt.id+"/models", tt.body)
			require.Equal(t, tt.wantStatus, response.Code, response.Body.String())
			var body struct {
				StatusCode int    `json:"statusCode"`
				Details    string `json:"details"`
				Data       []struct{ ID string }
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
			require.Equal(t, tt.wantUpstream, body.StatusCode)
			if tt.wantModel != "" {
				require.Len(t, body.Data, 1)
				require.Equal(t, tt.wantModel, body.Data[0].ID)
			}
			if tt.wantUpstream == http.StatusUnauthorized {
				require.JSONEq(t, `{"error":"invalid fixture credential"}`, body.Details)
			}
		})
	}
}

func TestImageChannelHealthReportsEachUpstreamStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary/v1/models":
			if r.Method == http.MethodGet && r.Header.Get("X-API-Key") == "primary-fixture-key" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		case "/compat/v2/models":
			if r.Method == http.MethodGet && r.Header.Get("Authorization") == "Bearer openai-fixture-key" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(upstream.Close)
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	require.NoError(t, manager.AddImagesUpstream(config.UpstreamConfig{
		BaseURL: upstream.URL + "/compat/v2", ServiceType: "openai", AuthHeader: "bearer", APIKeys: []string{"openai-fixture-key"},
	}))
	require.NoError(t, manager.AddImagesUpstream(config.UpstreamConfig{
		BaseURL: upstream.URL + "/primary", ServiceType: "openai", AuthHeader: "x-api-key", APIKeys: []string{"primary-fixture-key"},
	}))
	app := httpbridge.NewApp()
	app.Post("/channels/ping", PingAllChannels(manager))
	app.Post("/channels/:id/ping", PingChannel(manager))

	type health struct {
		Index      int
		Success    bool
		Status     string
		StatusCode int
	}
	all := imageProbeResponse(app, http.MethodPost, "/channels/ping", "")
	require.Equal(t, http.StatusOK, all.Code, all.Body.String())
	var results struct{ Channels []health }
	require.NoError(t, json.Unmarshal(all.Body.Bytes(), &results))
	require.Equal(t, []health{
		{Index: 0, Success: true, Status: "healthy", StatusCode: http.StatusNoContent},
		{Index: 1, Status: "error", StatusCode: http.StatusServiceUnavailable},
	}, results.Channels)

	single := imageProbeResponse(app, http.MethodPost, "/channels/0/ping", "")
	require.Equal(t, http.StatusOK, single.Code)
	var status health
	require.NoError(t, json.Unmarshal(single.Body.Bytes(), &status))
	require.Equal(t, results.Channels[0], status)
	require.Equal(t, http.StatusBadRequest, imageProbeResponse(app, http.MethodPost, "/channels/invalid/ping", "").Code)
	require.Equal(t, http.StatusNotFound, imageProbeResponse(app, http.MethodPost, "/channels/99/ping", "").Code)
}
