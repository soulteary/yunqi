package providers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeDeepSeekRequestKeepsSupportedContextEditsAndBetaTokens(t *testing.T) {
	const raw = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}],` +
		`"context_management":{"edits":[null,{"type":"clear_thinking_20251015"},{"type":"clear_tool_uses_20250919","mode":"fixture"}],` +
		`"revision":9007199254740993}}`
	const expected = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}],` +
		`"context_management":{"edits":[null,{"type":"clear_tool_uses_20250919","mode":"fixture"}],"revision":9007199254740993}}`
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	client := httptest.NewRequest(http.MethodPost, "/v1/messages?fixture=1", strings.NewReader(raw))
	client.Header.Add("Anthropic-Beta", "context-management-2025-06-27, fixture-allowed, fixture-rejected")
	client.Header.Add("Anthropic-Beta", "context-management-2025-06-27")
	httpbridge.SetRequest(c, client)
	upstream := &config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://deepseek.example.test/custom/v2alpha/",
		LearnedCompatTraits:       map[string]bool{string(config.TraitUnsupportedBetaHeader): true},
		LearnedRejectedBetaTokens: []string{"fixture-rejected"}}
	req, sent, err := (&ClaudeProvider{}).ConvertToProviderRequest(c, upstream, "fixture-key")
	require.NoError(t, err)
	defer req.Body.Close()
	assert.Equal(t, "/custom/v2alpha/messages", req.URL.Path)
	assert.Equal(t, "1", req.URL.Query().Get("fixture"))
	assert.Equal(t, []string{"fixture-allowed"}, req.Header.Values("Anthropic-Beta"))
	assert.JSONEq(t, expected, string(sent))
	assert.Contains(t, string(sent), `"revision":9007199254740993`)
	forwarded, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, sent, forwarded)
}

func TestClaudeContextManagementFilterHandlesPartialAndUnrelatedShapes(t *testing.T) {
	deepSeek := &config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://deepseek.example.test"}
	for _, unchanged := range []string{`{"model":`, `{ "context_management":null }`,
		`{ "context_management":{"edits":"legacy"} }`, `{ "context_management":{"edits":[{"type":"fixture"}]} }`} {
		assert.Equal(t, unchanged, string(stripUnsupportedDeepSeekContextManagement([]byte(unchanged), deepSeek)))
	}
	const removable = `{"context_management":{"edits":[{"type":"clear_thinking_20251015"}]},"model":"fixture"}`
	assert.JSONEq(t, `{"model":"fixture"}`, string(stripUnsupportedDeepSeekContextManagement([]byte(removable), deepSeek)))
	assert.Equal(t, removable, string(stripUnsupportedDeepSeekContextManagement([]byte(removable),
		&config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://claude.example.test"})))
}

func TestClaudeThinkingProjectionHandlesLegacyPlaceholdersAndOtherMessageShapes(t *testing.T) {
	const raw = `{"messages":[null,{"role":"assistant","reasoning_content":"(no prior reasoning recorded)",` +
		`"content":[false,{"type":"thinking","thinking":" "},{"type":"text","text":"first","reasoning_content":"part one"},` +
		`{"type":"text","text":"second","reasoning_content":"part two"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":""}]},` +
		`{"role":"user","reasoning_content":"opaque","content":"fixture"}]}`
	const expected = `{"messages":[null,{"role":"assistant","content":[{"type":"thinking","thinking":"part onepart two"},` +
		`false,{"type":"text","text":"first"},{"type":"text","text":"second"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"[prior assistant response unavailable]"}]},` +
		`{"role":"user","reasoning_content":"opaque","content":"fixture"}]}`
	assert.JSONEq(t, expected, string(convertReasoningContentToThinkingBlocks([]byte(raw), true)))
	for _, unchanged := range []string{`{"messages":`, `{ "messages":{} }`, `{ "messages":[{"role":"assistant","content":"text"}] }`} {
		assert.Equal(t, unchanged, string(convertReasoningContentToThinkingBlocks([]byte(unchanged), false)))
	}
}

func TestClaudeEmptyTextFilterKeepsAnnotatedAndOpaqueBlocks(t *testing.T) {
	const raw = `{"messages":[null,{"role":"user","content":"plain"},` +
		`{"role":"assistant","content":[false,{"type":"text","text":""},{"type":"text","text":"","citations":[]},` +
		`{"type":"text","text":"preserved"}]}],"sequence":9007199254740993}`
	const expected = `{"messages":[null,{"role":"user","content":"plain"},` +
		`{"role":"assistant","content":[false,{"type":"text","text":"","citations":[]},` +
		`{"type":"text","text":"preserved"}]}],"sequence":9007199254740993}`
	got := stripEmptyTextBlocksFromBody([]byte(raw))
	assert.JSONEq(t, expected, string(got))
	assert.Contains(t, string(got), `"sequence":9007199254740993`)
	for _, unchanged := range []string{`{"messages":`, `{ "messages":false }`, `{ "messages":[{"content":"plain"}] }`} {
		assert.Equal(t, unchanged, string(stripEmptyTextBlocksFromBody([]byte(unchanged))))
	}
}
