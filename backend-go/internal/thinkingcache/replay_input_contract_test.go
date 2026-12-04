package thinkingcache

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestClaudeReplayIdentifiesDeepSeekByRequestModel(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	upstream := &config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://provider.example.test"}
	const session = "fixture-model-fallback"
	require.True(t, StoreClaudeThinkingForContent(session, "reply", "fixture reasoning"))
	input := []byte(`{"model":"DeepSeek-V4-Pro","thinking":{"type":"adaptive"},"messages":[null,{"role":"assistant"},{"role":"assistant","content":"reply"}]}`)

	patched, count := InjectCachedClaudeThinking(input, session, upstream)
	require.Equal(t, 1, count)
	require.JSONEq(t, `{"model":"DeepSeek-V4-Pro","thinking":{"type":"adaptive"},"messages":[null,{"role":"assistant"},{"role":"assistant","content":[{"type":"thinking","thinking":"fixture reasoning"},{"type":"text","text":"reply"}]}]}`, string(patched))
}

func TestClaudeReplayLeavesIneligibleRequestsUnchanged(t *testing.T) {
	upstream := &config.UpstreamConfig{ServiceType: "claude", BaseURL: "https://provider.example.test"}
	for _, tc := range []struct {
		name, session, body string
	}{
		{"blank session", " ", `{"model":"deepseek-v4-pro","thinking":{"type":"enabled"},"messages":[]}`},
		{"broken JSON", "fixture", `{"model":`},
		{"different provider model", "fixture", `{"model":"claude","thinking":{"type":"enabled"},"messages":[]}`},
		{"disabled thinking", "fixture", `{"model":"deepseek-v4-pro","thinking":{"type":"disabled"},"messages":[]}`},
		{"missing thinking configuration", "fixture", `{"model":"deepseek-v4-pro","messages":[]}`},
		{"invalid message history", "fixture", `{"model":"deepseek-v4-pro","thinking":{"type":"enabled"},"messages":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []byte(tc.body)
			patched, count := InjectCachedClaudeThinking(input, tc.session, upstream)
			require.Zero(t, count)
			require.Equal(t, input, patched)
		})
	}
}

func TestThinkingCacheRejectedFilesystemPathRetainsMemoryEntries(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	const session = "fixture-in-memory"
	require.True(t, StoreClaudeThinkingForContent(session, "reply", "fixture reasoning"))
	path := filepath.Join(t.TempDir(), "existing-file")
	require.NoError(t, os.WriteFile(path, []byte("fixture"), 0o600))
	require.Error(t, Configure(Config{DBPath: filepath.Join(path, "cache.sqlite")}))

	value, ok := LookupClaudeThinkingForContent(session, "reply")
	require.True(t, ok)
	require.Equal(t, "fixture reasoning", value)
}
