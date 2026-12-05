package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryCapabilityProbesClassifyUnsupportedEmptyAndRejectedResponses(t *testing.T) {
	const fixtureModel = "fixture-chat-model"
	channel := &config.UpstreamConfig{ServiceType: "openai"}
	unsupported := runDiscoveryToolCallProbe(channel, "", "fixture-key", "", fixtureModel, nil)
	require.False(t, unsupported.Tested)
	require.NotEmpty(t, unsupported.Evidence)
	unknownVision := runDiscoveryVisionProbe(channel, "", "fixture-key", "", fixtureModel)
	require.False(t, unknownVision.Tested)
	require.NotEmpty(t, unknownVision.Evidence)
	missingVisionModel := runDiscoveryVisionProbe(channel, "chat", "fixture-key", "", "  ")
	require.False(t, missingVisionModel.Tested)
	require.Contains(t, missingVisionModel.Evidence, "模型")

	invalidTool := runDiscoveryToolCallProbe(channel, "chat", "fixture-key", "http://%", fixtureModel, nil)
	invalidVision := runDiscoveryVisionProbe(channel, "chat", "fixture-key", "http://%", fixtureModel)
	for _, decision := range []DiscoveryCapabilityProbeResult{invalidTool, invalidVision} {
		require.False(t, decision.Tested)
		require.NotEmpty(t, decision.Error)
	}

	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/denied/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(fixture.Close)
	noTool := runDiscoveryToolCallProbe(channel, "chat", "fixture-key", fixture.URL, fixtureModel, nil)
	require.True(t, noTool.Tested)
	require.False(t, noTool.Supported)
	require.Empty(t, noTool.Error)
	require.Contains(t, noTool.Evidence, "响应为空")
	denied := runDiscoveryVisionProbe(channel, "chat", "fixture-key", fixture.URL+"/denied", fixtureModel)
	require.True(t, denied.Tested)
	require.False(t, denied.Supported)
	require.Equal(t, http.StatusForbidden, denied.StatusCode)
	require.Equal(t, "HTTP 403", denied.Error)
}

func TestGeminiDiscoveryVisionProbeSendsAnImageAndReportsProviderEvidence(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Contents []struct {
				Parts []struct {
					InlineData struct{ MimeType, Data string }
				}
			}
		}
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "streamGenerateContent") {
			t.Errorf("unexpected Gemini endpoint: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Contents) != 1 || len(request.Contents[0].Parts) != 2 {
			t.Errorf("invalid Gemini vision payload: %+v err=%v", request, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		image := request.Contents[0].Parts[1].InlineData
		if image.MimeType != "image/png" || image.Data != discoveryVisionProbeImageBase64 {
			t.Errorf("unexpected Gemini image part mime=%q", image.MimeType)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]}}]}\n\n")
	}))
	t.Cleanup(fixture.Close)
	probe := runDiscoveryVisionProbe(&config.UpstreamConfig{ServiceType: "gemini"}, "gemini", "fixture-key", fixture.URL, "gemini-fixture-model")
	require.True(t, probe.Tested)
	require.True(t, probe.Supported, "%+v", probe)
	require.Equal(t, http.StatusOK, probe.StatusCode)
	require.Contains(t, probe.Evidence, "gemini-fixture-model")
}

func TestDiscoveryToolEvidenceRequiresAMatchingProviderCall(t *testing.T) {
	for _, tc := range []struct{ protocol, message, call string }{
		{"messages", `{"type":"content_block_start","content_block":{"type":"text","text":"fixture-tool"}}`, `{"type":"content_block_start","content_block":{"type":"server_tool_use","name":"fixture-tool"}}`},
		{"chat", `{"choices":[null,{}, {"delta":{"tool_calls":[null,{"name":"other"}],"content":"fixture-tool"}}]}`, `{"choices":[{"delta":{"tool_calls":[{"name":"fixture-tool"}]}}]}`},
		{"responses", `{"response":{"output":[null,{"type":"message","name":"fixture-tool"}]}}`, `{"response":{"output":[{"type":"custom_tool_call","name":"fixture-tool"}]}}`},
		{"gemini", `{"candidates":[null,{}, {"content":{}}, {"content":{"parts":[null,{"text":"fixture-tool"}]}}]}`, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"fixture-tool"}}]}}]}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			plainEvents := []string{"", "[DONE]", "{", tc.message}
			require.False(t, discoverySSEHasToolCall(plainEvents, tc.protocol, "fixture-tool"))
			require.True(t, discoverySSEHasToolCall(append(plainEvents, tc.call), tc.protocol, "fixture-tool"))
		})
	}
}

func TestDiscoveryModelRecommendationKeepsAvailableProtocolPreference(t *testing.T) {
	success := map[string][]string{"responses": {"responses-model"}, "chat": {"chat-model"}}
	require.Equal(t, []string{"chat-model"}, discoveryEffectiveSuccessModels("gemini", "chat", success))
	selected := DiscoverySelectedModels{Primary: "missing", Fast: "other"}
	require.Equal(t, "chat-model", discoveryCompatProbeModel("chat", selected, success["chat"]))
	require.Empty(t, discoveryCompatProbeModel("gemini", DiscoverySelectedModels{}, nil))
	protocols := []DiscoveryProtocolResult{{Protocol: "chat", Success: true}, {Protocol: "messages", Success: true}}
	require.Equal(t, "chat", recommendDiscoveryChannelKind("", []string{"codex"}, protocols))
	require.Equal(t, "messages", recommendDiscoveryChannelKind("", []string{"claude-code"}, protocols))
}
