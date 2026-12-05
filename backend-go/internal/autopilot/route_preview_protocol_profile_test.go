package autopilot

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestRoutePreviewDetectsAttachmentsAndOperationsByProtocol(t *testing.T) {
	cfg := baseTestConfig()
	_, cfgManager, cleanup := createTestScheduler(t, cfg)
	defer cleanup()
	cfgManager.CloseWatcher()
	router := setupRoutePreviewTestRouter(t, createTestSmartRouter(t, cfgManager), nil)
	for _, tc := range []struct {
		name, kind, operation, body, wantOperation string
		vision, document, tools, reasoning         bool
		effort                                     string
	}{
		{name: "nested Responses files and images", kind: "responses", operation: " compaction ", body: `{"model":"fixture","input":[{"type":"message","content":[{"type":"input_image","image_url":"fixture"},{"type":"input_file","file_id":"fixture"}]}],"tools":[{"type":"function","name":"fixture"}],"reasoning":{"type":"high"}}`, wantOperation: "summarize", vision: true, document: true, tools: true, reasoning: true, effort: "high"},
		{name: "nested Messages operations", kind: "messages", operation: "classification", body: `{"model":"fixture","messages":[{"role":"user","content":[{"type":"container","content":[{"type":"image_url","image_url":"fixture"},{"type":"document","source":{"type":"base64","data":"fixture"}}]}]}],"thinking":{"type":"disabled"},"tools":[]}`, wantOperation: "classification", vision: true, document: true, effort: "off"},
		{name: "Gemini file attachments and reasoning", kind: "gemini", body: `{"model":"fixture","contents":[{"parts":[{"text":"fixture"},{"fileData":{"mimeType":"application/pdf","fileUri":"fixture"}}]}],"generationConfig":{"thinkingConfig":{"thinkingInclude":"high","budget":1}}}`, wantOperation: "completion", vision: true, document: true, reasoning: true, effort: "high"},
		{name: "explicit image edits", kind: "images", operation: "edits", body: `{"model":"fixture","prompt":"edit fixture"}`, wantOperation: "image_edit"},
		{name: "explicit image variations", kind: "images", operation: "variations", body: `{"model":"fixture","prompt":"alternate fixture"}`, wantOperation: "image_variation"},
		{name: "explicit image generation", kind: "images", operation: "generation", body: `{"model":"fixture","prompt":"draw fixture"}`, wantOperation: "image_generation"},
		{name: "vectors default to embedding", kind: "vectors", body: `{"model":"fixture","input":"fixture","dimensions":512}`, wantOperation: "embedding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := json.Marshal(RoutePreviewRequest{ChannelKind: tc.kind, Operation: tc.operation, Body: json.RawMessage(tc.body)})
			require.NoError(t, err)
			resp := postRoutePreview(t, router, string(req), nil)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var decoded RoutePreviewResponse
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &decoded))
			profile := decoded.ExtractedProfile
			require.NotNil(t, profile)
			require.Equal(t, tc.wantOperation, profile.Operation)
			require.Equal(t, tc.vision, profile.VisionNeed)
			require.Equal(t, tc.document, profile.DocumentNeed)
			require.Equal(t, tc.tools, profile.ToolUseNeed)
			require.Equal(t, tc.reasoning, profile.ReasoningNeed)
			require.Equal(t, tc.effort, string(profile.ClientEffort))
			require.Equal(t, tc.effort != "", profile.ClientEffortExplicit)
			if tc.kind == "vectors" {
				require.Equal(t, 512, profile.EmbeddingDimension)
			}
		})
	}
}

func TestRoutePreviewReasoningClassificationDistinguishesDisabledAndNestedSignals(t *testing.T) {
	for _, tc := range []struct {
		payload string
		want    bool
	}{
		{`{"reasoning":false}`, false},
		{`{"reasoning":true}`, true},
		{`{"reasoning":[]}`, false},
		{`{"reasoning":["effort"]}`, true},
		{`{"generationConfig":{"thinkingConfig":{"budget":0}}}`, false},
		{`{"generationConfig":{"thinkingConfig":{"budget":1}}}`, true},
		{`{"generationConfig":{"thinkingConfig":{"type":"none","budget":42}}}`, false},
	} {
		require.Equal(t, tc.want, routePreviewNeedsReasoning(parseRoutePreviewBody([]byte(tc.payload))), tc.payload)
	}
	require.Equal(t, "image_generation", normalizeRoutePreviewOperation(scheduler.ChannelKindImages, "unknown", nil))
	require.Equal(t, "embedding", normalizeRoutePreviewOperation(scheduler.ChannelKindVectors, "unknown", nil))
	require.False(t, detectDocumentInRoutePreviewBody([]byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"audio/wav"}},{"inlineData":{"mimeType":"image/png"}},{"text":"fixture"}]}]}`)))
}
