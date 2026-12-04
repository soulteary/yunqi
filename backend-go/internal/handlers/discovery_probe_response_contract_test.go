package handlers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestDiscoveryToolProbeRecognizesProtocolToolFrames(t *testing.T) {
	for _, tc := range []struct {
		name, kind, service, toolPath string
		frames                        []string
		recommendation                string
	}{
		{
			name: "Gemini function call", kind: "gemini", service: "gemini", toolPath: "tools.0.functionDeclarations.0.name",
			frames:         []string{`{"candidates":[null,{}, {"content":{}}, {"content":{"parts":[null,{"text":"looked helpful"},{"functionCall":{"name":"other"}}]}}]}`, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"ccx_probe"}}]}}]}`},
			recommendation: "codexToolCompat",
		},
		{
			name: "Chat tool call", kind: "chat", service: "openai", toolPath: "tools.0.function.name",
			frames:         []string{`{"choices":[null,{}, {"delta":{"tool_calls":[null,{}, {"name":"other"}, {"function":{"name":"other"}}, {"function":{"name":"ccx_probe"}}]}}]}`},
			recommendation: "codexToolCompat",
		},
		{
			name: "legacy Chat function call", kind: "chat", service: "openai", toolPath: "tools.0.function.name",
			frames:         []string{`{"choices":[{"delta":{"function_call":{"name":"ccx_probe"}}}]}`},
			recommendation: "codexToolCompat",
		},
		{
			name: "Responses completed output", kind: "responses", service: "responses", toolPath: "tools.0.name",
			frames:         []string{`{"type":"response.completed","response":{"output":[null,{"type":"message","name":"ccx_probe"},{"type":"custom_tool_call","name":"ccx_probe"}]}}`},
			recommendation: "codexNativeToolPassthrough",
		},
		{
			name: "Claude server tool", kind: "messages", service: "claude", toolPath: "tools.0.name",
			frames:         []string{`{"type":"content_block_start","content_block":{"type":"server_tool_use","name":"ccx_probe"}}`},
			recommendation: "codexToolCompat",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				body, err := io.ReadAll(request.Body)
				assert.NoError(t, err)
				assert.Equal(t, discoveryToolProbeName, gjson.GetBytes(body, tc.toolPath).String())
				writeDiscoveryProbeFrames(w, tc.frames)
			}))
			t.Cleanup(server.Close)
			result := runDiscoveryToolCallProbe(&config.UpstreamConfig{ServiceType: tc.service}, tc.kind, "fixture-probe-key", server.URL, "fixture-model", []string{" CoDeX "})
			require.True(t, result.Tested)
			require.True(t, result.Supported)
			require.Equal(t, http.StatusOK, result.StatusCode)
			require.Empty(t, result.Error)
			require.Equal(t, map[string]bool{tc.recommendation: true}, result.Recommendation)
		})
	}
}

func TestDiscoveryProbeDistinguishesTextVisionAndUpstreamErrors(t *testing.T) {
	const outputText = `{"type":"response.completed","response":{"output":[null,{}, {"content":[null,{"type":"output_text","text":"ok"}]}]}}`
	for _, tc := range []struct {
		name                string
		probe               func(*config.UpstreamConfig, string, string, string, string) DiscoveryCapabilityProbeResult
		status              int
		frame, wantEvidence string
		wantSupported       bool
	}{
		{name: "text is not a tool call", probe: runToolProbeWithoutDiscoveryClients, status: http.StatusOK, frame: outputText, wantEvidence: "未按强制 tool_choice"},
		{name: "completed text confirms vision", probe: runDiscoveryVisionProbe, status: http.StatusOK, frame: outputText, wantEvidence: "fixture-model", wantSupported: true},
		{name: "empty content does not confirm vision", probe: runDiscoveryVisionProbe, status: http.StatusOK, frame: `{"type":"response.completed","response":{"output":[{"content":[{"text":" "}]}]}}`, wantEvidence: "响应为空"},
		{name: "provider rejects probe", probe: runDiscoveryVisionProbe, status: http.StatusUnprocessableEntity, wantEvidence: "HTTP 422"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status != http.StatusOK {
					http.Error(w, "fixture did not accept the request", tc.status)
					return
				}
				writeDiscoveryProbeFrames(w, []string{tc.frame})
			}))
			t.Cleanup(server.Close)
			result := tc.probe(&config.UpstreamConfig{ServiceType: "responses"}, "responses", "fixture-probe-key", server.URL, "fixture-model")
			require.True(t, result.Tested)
			require.Equal(t, tc.wantSupported, result.Supported)
			require.Equal(t, tc.status, result.StatusCode)
			require.Contains(t, result.Evidence, tc.wantEvidence)
			if tc.status == http.StatusUnprocessableEntity {
				require.Contains(t, result.Error, "fixture did not accept the request")
			} else {
				require.Empty(t, result.Error)
			}
		})
	}
}

func runToolProbeWithoutDiscoveryClients(channel *config.UpstreamConfig, kind, key, baseURL, model string) DiscoveryCapabilityProbeResult {
	return runDiscoveryToolCallProbe(channel, kind, key, baseURL, model, nil)
}

func writeDiscoveryProbeFrames(w http.ResponseWriter, frames []string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, "data: invalid JSON\n\n")
	for _, frame := range frames {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
