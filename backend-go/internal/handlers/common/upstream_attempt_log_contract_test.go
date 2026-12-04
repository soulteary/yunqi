package common

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamAttemptLogMatchesSentModelAndMasksKey(t *testing.T) {
	const model = "fixture-original"
	const key = "fixture-prefix-sensitive-key-suffix"
	const payload = `{"model":"fixture-original","messages":[]}`
	for _, tc := range []struct {
		name, target, reason, wantModel, wantMapping string
	}{
		{name: "passthrough", wantModel: model, wantMapping: "passthrough"},
		{name: "resolved model", target: "fixture-mapped", wantModel: "fixture-mapped", wantMapping: "auto_resolve"},
		{name: "unavailable mapping", reason: "no_capable_model", wantModel: model, wantMapping: "fail_open:no_capable_model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode provider request: %v", err)
					http.Error(w, "invalid fixture request", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, body.Model)
			}))
			t.Cleanup(server.Close)
			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
				Name: "fixture-upstream", ChannelUID: "fixture-log-channel", BaseURL: server.URL,
				APIKeys: []string{key}, Status: "active", ServiceType: "openai", AutoManaged: true,
			})
			t.Cleanup(cleanup)
			channel := cfg.GetConfig().Upstream[0]
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(payload)))

			var captured bytes.Buffer
			oldOutput := log.Writer()
			log.SetOutput(&captured)
			t.Cleanup(func() { log.SetOutput(oldOutput) })

			var policy *autopilot.EndpointAttemptPolicy
			if tc.target != "" || tc.reason != "" {
				policy = &autopilot.EndpointAttemptPolicy{ResolvedTargetForBinding: func(_, _, _ string) (*autopilot.ResolvedRouteTarget, string) {
					if tc.target == "" {
						return nil, tc.reason
					}
					return &autopilot.ResolvedRouteTarget{Model: tc.target}, ""
				}}
			}
			handled, usedKey, _, exhausted, _, err := TryUpstreamWithAllKeys(
				c, &config.EnvConfig{EnableRequestLogs: true}, cfg, sch, scheduler.ChannelKindMessages,
				"Messages", mm, &channel, BuildDefaultURLResults([]string{server.URL}), []byte(payload), nil, false,
				func(up *config.UpstreamConfig, failed map[string]bool) (string, error) {
					return cfg.GetNextAPIKey(up, failed, "Messages")
				},
				func(c fiber.Ctx, up *config.UpstreamConfig, _ string) (*http.Request, error) {
					return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, up.BaseURL,
						bytes.NewReader(GetEffectiveRequestBody(c, []byte(payload))))
				},
				func(string) {}, nil, nil,
				func(c fiber.Ctx, response *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
					defer func() { _ = response.Body.Close() }()
					return nil, PassthroughResponse(c, response)
				},
				model, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages), WithEndpointAttemptPolicy(policy),
			)
			require.NoError(t, err)
			require.Nil(t, exhausted)
			require.True(t, handled)
			assert.Equal(t, key, usedKey)
			assert.Equal(t, tc.wantModel, recorder.Body.String())
			log.SetOutput(oldOutput)
			output := captured.String()
			assert.Contains(t, output, "[Messages-UpstreamAttempt]")
			assert.Contains(t, output, `"fixture-original" -> "`+tc.wantModel+`"`)
			assert.Contains(t, output, "映射="+tc.wantMapping)
			assert.Contains(t, output, "key="+utils.MaskAPIKey(key))
			assert.NotContains(t, output, key)
		})
	}
}
