package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/warmup"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUpstreamDeprecatedParameterLearningStaysOnCredentialAndModel(t *testing.T) {
	const primary, backup = "fixture-primary", "fixture-backup"
	const affectedModel, otherModel = "fixture-model", "fixture-neighbor-model"
	const channelUID = "deprecated-parameter-channel"

	oldCache := deprecatedParamCache
	deprecatedParamCache = config.NewDeprecatedParamCache()
	t.Cleanup(func() { deprecatedParamCache = oldCache })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if gjson.GetBytes(body, "model").String() == affectedModel && gjson.GetBytes(body, "temperature").Exists() {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"temperature is no longer supported"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)

	cfg, sch, manager, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: channelUID, BaseURL: server.URL, Status: "active", ServiceType: "claude",
		APIKeys: []string{primary, backup},
	})
	t.Cleanup(cleanup)
	upstream := cfg.GetConfig().Upstream[0]

	forward := func(model string, temperatures []bool) {
		t.Helper()
		requestBody := `{"model":"` + model + `","temperature":0.6,"top_p":0.7,"messages":[{"role":"user","content":"hello"}]}`
		w := httptest.NewRecorder()
		c, _ := httpbridge.TestContext(w)
		httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(requestBody)))
		var actualTemperatures []bool
		handled, key, _, failoverErr, _, err := TryUpstreamWithAllKeys(
			c, config.NewEnvConfig(), cfg, sch, scheduler.ChannelKindMessages, "Messages", manager, &upstream,
			[]warmup.URLLatencyResult{{URL: server.URL, OriginalIdx: 0}}, []byte(requestBody), nil, false,
			func(candidate *config.UpstreamConfig, failed map[string]bool) (string, error) {
				return cfg.GetNextAPIKey(candidate, failed, "Messages")
			},
			func(c fiber.Ctx, candidate *config.UpstreamConfig, key string) (*http.Request, error) {
				body := GetEffectiveRequestBody(c, []byte(requestBody))
				require.Equal(t, primary, key)
				require.Equal(t, model, gjson.GetBytes(body, "model").String())
				require.Equal(t, 0.7, gjson.GetBytes(body, "top_p").Float())
				require.Equal(t, "hello", gjson.GetBytes(body, "messages.0.content").String())
				actualTemperatures = append(actualTemperatures, gjson.GetBytes(body, "temperature").Exists())
				return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, candidate.BaseURL, strings.NewReader(string(body)))
			},
			func(string) {}, nil, nil,
			func(c fiber.Ctx, response *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
				defer response.Body.Close()
				_, err := io.Copy(httpbridge.Writer(c), response.Body)
				return nil, err
			},
			model, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
		)
		require.NoError(t, err)
		require.Nil(t, failoverErr)
		require.True(t, handled)
		require.Equal(t, primary, key)
		require.JSONEq(t, `{"ok":true}`, w.Body.String())
		require.Equal(t, temperatures, actualTemperatures)
	}

	forward(affectedModel, []bool{true, false})
	forward(affectedModel, []bool{false})
	forward(otherModel, []bool{true})
	require.Equal(t, []string{"temperature"}, deprecatedParamCache.Params(channelUID, autopilot.KeyHashFromAPIKey(primary), affectedModel))
	require.Empty(t, deprecatedParamCache.Params(channelUID, autopilot.KeyHashFromAPIKey(backup), affectedModel))
}
