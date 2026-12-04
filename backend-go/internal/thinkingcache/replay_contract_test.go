package thinkingcache

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestClaudeAssistantFingerprintPreservesMeaningfulContentAndToolIdentity(t *testing.T) {
	plain := decodeFingerprintFixture(t, `[{"type":"text","text":"review status"},{"type":"server_tool_use","input":{"query":["now",{"step":3}],"scope":"today"},"id":"tool-original"},{"type":"tool_result","tool_use_id":"tool-original","content":[{"type":"text","text":"done"}]}]`)
	enriched := decodeFingerprintFixture(t, `[null,{"type":"text","text":""},{"type":"redacted_thinking","data":"synthetic"},{"type":"text","text":"review status","cache_control":{"type":"ephemeral"}},{"type":"server_tool_use","id":"tool-original","input":{"scope":"today","query":["now",{"step":3}]}},{"type":"tool_result","tool_use_id":"tool-original","content":[{"type":"text","text":"done"}],"signature":"alternate"}]`)
	exact := FingerprintClaudeAssistantContent(plain)
	require.NotEmpty(t, exact)
	require.Equal(t, exact, FingerprintClaudeAssistantContent(enriched))

	changed := decodeFingerprintFixture(t, `[{"type":"server_tool_use","id":"tool-original","input":{"scope":"tomorrow"}}]`)
	changedID := decodeFingerprintFixture(t, `[{"type":"server_tool_use","id":"tool-other","input":{"scope":"tomorrow"}}]`)
	require.NotEqual(t, exact, FingerprintClaudeAssistantContent(changed))
	require.Equal(t, FingerprintClaudeAssistantToolUseSignature(plain), FingerprintClaudeAssistantToolUseSignature(changed))
	require.NotEqual(t, FingerprintClaudeAssistantToolUseSignature(plain), FingerprintClaudeAssistantToolUseSignature(changedID))
	require.Empty(t, ClaudeAssistantContentFingerprints(decodeFingerprintFixture(t, `[null,{"type":"thinking"},{"type":"text","text":""}]`)))
}

func TestClaudeCollectorOrdersIndexedContentAndRetainsInitialArguments(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	var collector ClaudeStreamCollector
	collector.ProcessEvent(strings.Join([]string{
		"event: content_block_delta", `data: {`, `data: [DONE]`,
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"result"}}`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"tool-fixture","input":{"ready":true}}}`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"interrupted\":"}}`,
		`data: {"type":"content_block_stop","index":2}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking"}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"redacted_thinking_delta","text":"synthetic thought"}}`,
		`data: {"type":"content_block_start","index":4,"content_block":{"type":"tool_result","tool_use_id":"tool-fixture","content":"done"}}`,
		`data: {"type":"content_block_delta","index":"not-an-index","delta":{"type":"text_delta","text":"discarded"}}`,
	}, "\n"))
	want := decodeFingerprintFixture(t, `[{"type":"server_tool_use","id":"tool-fixture","input":{"ready":true}},{"type":"text","text":"result"},{"type":"tool_result","tool_use_id":"tool-fixture","content":"done"}]`)
	require.Equal(t, want, collector.Content())
	require.True(t, collector.Store("fixture-stream"))
	value, ok := LookupClaudeThinkingForContent("fixture-stream", want)
	require.True(t, ok)
	require.Equal(t, "synthetic thought", value)
}

func TestClaudeThinkingReplayPreservesTextAndCallerThinking(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	upstream := &config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://api.deepseek.com/anthropic"}
	const session = "fixture-history"
	require.True(t, StoreClaudeThinkingForContent(session, "previous reply", "synthetic replay"))
	request := []byte(`{"model":"deepseek-v4-pro","thinking":{"type":"enabled"},"messages":[{"role":"assistant","content":"previous reply"},{"role":"assistant","content":[{"type":"thinking","thinking":"already present"},{"type":"text","text":"previous reply"}]},{"role":"user","content":"next"}]}`)
	patched, count := InjectCachedClaudeThinking(request, session, upstream)
	require.Equal(t, 1, count)
	require.Contains(t, string(patched), `"content":[{"thinking":"synthetic replay","type":"thinking"},{"text":"previous reply","type":"text"}]`)
	require.Equal(t, 1, strings.Count(string(patched), "already present"))
	again, count := InjectCachedClaudeThinking(patched, session, upstream)
	require.Zero(t, count)
	require.Equal(t, patched, again)
}

func TestThinkingCacheInMemoryTTLReconfigurationExpiresStoredSessions(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	synctest.Test(t, func(t *testing.T) {
		require.NoError(t, Configure(Config{TTL: 4 * time.Hour}))
		require.True(t, StoreResponsesReasoning("stale", "fixture-item", "expired fixture value"))
		require.True(t, StoreClaudeThinkingForContent("stale", "old reply", "expired fixture thought"))
		time.Sleep(2 * time.Hour)
		require.True(t, StoreResponsesReasoning("recent", "fixture-item", "retained fixture value"))
		require.NoError(t, Configure(Config{TTL: time.Minute}))
		_, ok := LookupResponsesReasoning("stale", "fixture-item")
		require.False(t, ok)
		_, ok = LookupLatestClaudeThinkingForSession("stale")
		require.False(t, ok)
		time.Sleep(time.Hour - time.Second)
		value, ok := LookupResponsesReasoning("recent", "fixture-item")
		require.True(t, ok)
		require.Equal(t, "retained fixture value", value)
		time.Sleep(time.Second)
		_, ok = LookupResponsesReasoning("recent", "fixture-item")
		require.False(t, ok)
	})
}

func decodeFingerprintFixture(t *testing.T, source string) []interface{} {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(source))
	decoder.UseNumber()
	var content []interface{}
	require.NoError(t, decoder.Decode(&content))
	return content
}
