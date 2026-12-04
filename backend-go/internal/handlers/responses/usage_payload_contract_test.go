package responses

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/types"
)

func TestResponsesUsagePatchReassemblesMultilineCompletion(t *testing.T) {
	const event = "id: 12\nevent: response.completed\n" +
		`data: {"type":"response.completed",` + "\n" +
		`data:"response":{"id":"resp_12","status":"completed"}}` + "\n\n"
	request := []byte(`{"model":"model-alias","input":"Summarize the last user message."}`)
	patched, in, out := injectResponsesUsageToCompletedEventWithLogTag(event, request, "Proposed schedule", debugResponsesUsageConfig(), "")
	if !strings.HasPrefix(patched, "id: 12\nevent: response.completed\ndata: ") || strings.Count(patched, "data:") != 1 {
		t.Fatalf("SSE framing or event identity changed: %q", patched)
	}
	start := strings.Index(patched, "\ndata: ")
	var completed struct {
		Response types.ResponsesResponse `json:"response"`
	}
	if err := json.Unmarshal([]byte(patched[start+7:]), &completed); err != nil {
		t.Fatalf("parse patched completion: %v", err)
	}
	got := completed.Response
	if got.ID != "resp_12" || got.Status != "completed" {
		t.Errorf("completion metadata = %+v", got)
	}
	if in <= 0 || out <= 0 || got.Usage.InputTokens != in || got.Usage.OutputTokens != out || got.Usage.TotalTokens != in+out {
		t.Fatalf("completion usage = %+v, estimates = (%d, %d)", got.Usage, in, out)
	}
}

func TestResponsesUsagePatchHandlesMissingEnvelopeAndPreservesNonCompletion(t *testing.T) {
	request := []byte(`{"model":"model-alias","input":"Summarize the last user message."}`)
	for _, event := range []string{
		"event: response.completed\ndata:" + `{"type":"response.completed"}` + "\n\n",
		"event: response.completed\ndata: {\ndata:" + `"type":"response.completed"}` + "\n\n",
	} {
		patched, input, output := injectResponsesUsageToCompletedEventWithLogTag(event, request, "Proposed schedule", debugResponsesUsageConfig(), "")
		detected, requiresPatch, usage := checkResponsesEventUsage(patched, false)
		if !detected || requiresPatch || usage.InputTokens != input || usage.OutputTokens != output || usage.TotalTokens != input+output {
			t.Fatalf("missing response envelope was not repaired: %+v (%t, %t)", usage, detected, requiresPatch)
		}
	}
	unrelated := "event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"hello"}` +
		"\n\ndata: " + strings.Repeat("invalid", 100) + "\n\n"
	if got, _, _ := injectResponsesUsageToCompletedEventWithLogTag(unrelated, request, "Proposed schedule", debugResponsesUsageConfig(), ""); got != unrelated {
		t.Fatalf("non-completion events were rewritten: %q", got)
	}
}

func debugResponsesUsageConfig() *config.EnvConfig {
	return &config.EnvConfig{EnableResponseLogs: true, LogLevel: "debug"}
}

func TestResponsesUsageCapturesSplitClaudeCacheAndAccumulatesCorrections(t *testing.T) {
	for _, tc := range []struct {
		name    string
		short   int
		long    int
		wantTTL string
	}{
		{"five-minute", 4, 0, "5m"},
		{"one-hour", 0, 7, "1h"},
		{"mixed", 4, 7, "mixed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := fmt.Sprintf("data: invalid\n\ndata: "+`{"type":"response.completed","response":{"usage":{"input_tokens":12,"output_tokens":8,"cache_creation_input_tokens":13,"cache_read_input_tokens":6,"cache_creation_5m_input_tokens":%d,"cache_creation_1h_input_tokens":%d}}}`+"\n\n", tc.short, tc.long)
			detected, needsTotal, delta := checkResponsesEventUsage(event, true)
			if !detected || !needsTotal || !delta.HasClaudeCache || delta.CacheTTL != tc.wantTTL {
				t.Fatalf("cache accounting = %+v (detected=%t, requires total=%t)", delta, detected, needsTotal)
			}
			collected := responsesStreamUsage{InputTokens: 22, OutputTokens: 5, TotalTokens: 35}
			updateResponsesStreamUsage(&collected, delta)
			assertCacheUpdate(t, collected, tc.short, tc.long, tc.wantTTL)
		})
	}
}

func assertCacheUpdate(t *testing.T, usage responsesStreamUsage, short, long int, ttl string) {
	t.Helper()
	if usage.InputTokens != 22 || usage.OutputTokens != 8 || usage.TotalTokens != 35 {
		t.Errorf("partial completion replaced cumulative totals: %+v", usage)
	}
	if !usage.HasClaudeCache || usage.CacheCreationInputTokens != 13 || usage.CacheReadInputTokens != 6 ||
		usage.CacheCreation5mInputTokens != short || usage.CacheCreation1hInputTokens != long || usage.CacheTTL != ttl {
		t.Fatalf("cumulative cache data = %+v", usage)
	}
}

func TestResponsesCompletedModelPatchPreservesNonTerminalPayloads(t *testing.T) {
	const fragment = `data: {"type":"response.in_progress","response":{"model":"provider-model"}}`
	const unparseable = "data: not JSON"
	const terminal = `data:{"type":"response.completed","response":{"id":"resp_1","model":"provider-model"}}`
	event := strings.Join([]string{"id: 4", fragment, unparseable, terminal, "", ""}, "\n")
	got := patchResponsesCompletedEventModel(event, "requested-alias", "")
	if !strings.HasPrefix(got, "id: 4\n"+fragment+"\n"+unparseable+"\n") {
		t.Fatalf("model rewrite modified earlier events: %q", got)
	}
	if !strings.Contains(got, `"id":"resp_1","model":"requested-alias"`) || strings.Count(got, "provider-model") != 1 {
		t.Fatalf("completed event lost identity or requested alias: %q", got)
	}
}

func TestResponsesUsageDetectionRequiresCompletedResponseWithUsage(t *testing.T) {
	event := "data: unparseable\n\ndata: " + `{"type":"response.completed"}` + "\n\ndata: " +
		`{"type":"response.completed","response":{"id":"resp_without_usage"}}` + "\n\n"
	if found, requiresPatch, result := checkResponsesEventUsage(event, true); found || requiresPatch || result != (responsesStreamUsage{}) {
		t.Fatalf("reported usage without a usage payload: %+v, (%t, %t)", result, found, requiresPatch)
	}
}
