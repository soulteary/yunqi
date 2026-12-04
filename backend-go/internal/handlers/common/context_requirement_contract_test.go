package common

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContextRequirementUsesProtocolSpecificOutputLimits(t *testing.T) {
	cfg := config.ContextRoutingConfig{DefaultOutputReserveTokens: 128}
	for _, tc := range []struct {
		name     string
		build    func([]byte, config.ContextRoutingConfig) *scheduler.ContextRequirement
		body     string
		output   int
		explicit bool
	}{
		{"Messages limit", BuildMessagesContextRequirement, `{"max_tokens":20,"messages":[{"role":"user","content":"Find a book"}]}`, 20, true},
		{"Chat current limit", BuildChatContextRequirement, `{"max_completion_tokens":24,"max_tokens":12,"messages":[{"role":"user","content":"Find a book"}]}`, 24, true},
		{"Chat legacy limit", BuildChatContextRequirement, `{"max_tokens":21,"messages":[{"role":"user","content":"Find a book"}]}`, 21, true},
		{"Responses current limit", BuildResponsesContextRequirement, `{"max_output_tokens":32,"max_tokens":12,"input":"Find a book"}`, 32, true},
		{"Responses legacy limit", BuildResponsesContextRequirement, `{"max_tokens":30,"input":"Find a book"}`, 30, true},
		{"invalid limit", BuildResponsesContextRequirement, `{"max_output_tokens":"100","input":"Find a book"}`, 128, false},
		{"zero limit", BuildMessagesContextRequirement, `{"max_tokens":0,"messages":[{"role":"user","content":"Find a book"}]}`, 128, false},
		{"missing request", BuildChatContextRequirement, "", 128, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.build([]byte(tc.body), cfg)
			require.NotNil(t, got)
			assert.Equal(t, tc.output, got.OutputTokens)
			assert.Equal(t, tc.explicit, got.ExplicitOutputMax)
			assert.Equal(t, got.InputTokens+tc.output, got.RequiredTokens)
		})
	}
}

func TestGeminiContextRequirementIncludesPositiveThinkingBudget(t *testing.T) {
	cfg := config.ContextRoutingConfig{DefaultOutputReserveTokens: 128}
	for _, tc := range []struct {
		name     string
		body     string
		thinking int
		output   int
		explicit bool
	}{
		{
			name:     "nested generation settings",
			body:     `{"contents":[{"role":"user","parts":[{"text":"Find a book"}]}],"generationConfig":{"maxOutputTokens":40,"thinkingConfig":{"thinkingBudget":16}}}`,
			thinking: 16, output: 40, explicit: true,
		},
		{
			name:     "legacy top-level overrides",
			body:     `{"maxOutputTokens":30,"thinkingConfig":{"thinkingBudget":10},"generationConfig":{"maxOutputTokens":41,"thinkingConfig":{"thinkingBudget":16}}}`,
			thinking: 10, output: 30, explicit: true,
		},
		{
			name:   "automatic thinking and output reserve",
			body:   `{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`,
			output: 128,
		},
		{name: "invalid request", body: "invalid JSON", output: 128},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.body)
			got := BuildGeminiContextRequirement(body, cfg)
			require.NotNil(t, got)
			assert.Equal(t, utils.EstimateGeminiRequestTokens(body)+tc.thinking, got.InputTokens)
			assert.Equal(t, tc.output, got.OutputTokens)
			assert.Equal(t, tc.explicit, got.ExplicitOutputMax)
			assert.Equal(t, got.InputTokens+tc.output, got.RequiredTokens)
		})
	}
}

func TestAgentContextRequirementUsesSpecificPositiveProfile(t *testing.T) {
	cfg := config.Config{AgentModelProfiles: map[string]config.AgentModelProfile{
		"fixture-large": {ContextWindowTokens: 32_768},
		"fixture-zero":  {},
		"*":             {ContextWindowTokens: 64_000},
	}}
	requirement := &scheduler.ContextRequirement{MinimumContextWindowTokens: 512}
	ApplyAgentModelProfile(nil, "fixture-large", cfg)
	for _, name := range []string{"", "fixture-unknown", "fixture-zero"} {
		ApplyAgentModelProfile(requirement, name, cfg)
		assert.Equal(t, 512, requirement.MinimumContextWindowTokens, "%s", name)
	}
	ApplyAgentModelProfile(requirement, "fixture-large", cfg)
	assert.Equal(t, 32_768, requirement.MinimumContextWindowTokens)
}
