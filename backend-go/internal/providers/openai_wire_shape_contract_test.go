package providers

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeOpenAIUsageKeepsExplicitZeroAndCacheCreationDetails(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      map[string]any
	}{
		{"native fields take precedence", `{"input_tokens":0,"prompt_tokens":17,"output_tokens":3,"completion_tokens":6,` +
			`"cache_read_input_tokens":0,"prompt_cache_hit_tokens":12,"cache_creation_input_tokens":7,` +
			`"cache_creation_5m_input_tokens":2,"cache_creation_1h_input_tokens":5,"cache_ttl":"1h"}`,
			map[string]any{"input_tokens": 0, "output_tokens": 3, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 7,
				"cache_creation_5m_input_tokens": 2, "cache_creation_1h_input_tokens": 5, "cache_ttl": "1h"}},
		{"nested prompt cache", `{"prompt_tokens_details":{"cached_tokens":13},"cache_ttl":""}`,
			map[string]any{"cache_read_input_tokens": 13}},
		{"invalid numeric types", `{"input_tokens":"12","output_tokens":null,"cache_creation_input_tokens":"7","cache_creation_5m_input_tokens":[],` +
			`"cache_creation_1h_input_tokens":{},"cache_ttl":4,"input_tokens_details":{"cached_tokens":"8"}}`, nil},
		{"null usage", `null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var usage map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &usage))
			assert.Equal(t, tc.want, normalizeOpenAIUsage(usage))
		})
	}
}

func TestOpenAINonStreamCacheExtractionKeepsPriorCountersAndPositiveFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		before    types.Usage
		want      types.Usage
	}{
		{"read detail and timed writes", `{"cache_read_input_tokens":0,"prompt_cache_hit_tokens":-1,"input_tokens_details":{"cached_tokens":4},` +
			`"prompt_tokens_details":{"cached_tokens":9},"cache_creation_input_tokens":3,"cache_creation_5m_input_tokens":1,"cache_creation_1h_input_tokens":2,"cache_ttl":"1h"}`,
			types.Usage{InputTokens: 17}, types.Usage{InputTokens: 17, CacheReadInputTokens: 4, CacheCreationInputTokens: 3,
				CacheCreation5mInputTokens: 1, CacheCreation1hInputTokens: 2, CacheTTL: "1h"}},
		{"invalid counters keep existing usage", `{"cache_read_input_tokens":12,"cache_creation_input_tokens":-2,` +
			`"cache_creation_5m_input_tokens":0,"cache_creation_1h_input_tokens":"6","cache_ttl":""}`,
			types.Usage{CacheReadInputTokens: 6, CacheCreationInputTokens: 8, CacheTTL: "5m"},
			types.Usage{CacheReadInputTokens: 6, CacheCreationInputTokens: 8, CacheTTL: "5m"}},
		{"missing usage preserves counters", `null`, types.Usage{CacheReadInputTokens: 2}, types.Usage{CacheReadInputTokens: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &raw))
			usage := tc.before
			extractOpenAICacheToUsage(raw, &usage)
			assert.Equal(t, tc.want, usage)
		})
	}
}

func TestOpenAIProviderConvertsMixedClaudeMessagesAndOrderedToolResults(t *testing.T) {
	const raw = `{"system":[{"type":"text","text":"fixture system"}],"messages":[` +
		`{"role":"tool","content":"legacy tool without id"},` +
		`{"role":"assistant","content":[null,{"type":"thinking","thinking":"first thought"},{"type":"thinking","thinking":"second thought"},` +
		`{"type":"text","text":"first"},{"type":"text","text":"second"},` +
		`{"type":"tool_use","id":"toolu_fixture","name":"lookup","input":{"city":"Paris"}}]},` +
		`{"role":"tool","content":[{"type":"text","text":"ignored tool message"},` +
		`{"type":"tool_result","tool_use_id":"toolu_fixture","content":"plain result"},` +
		`{"type":"tool_result","tool_use_id":"toolu_other","content":[{"type":"text","text":"structured result"}]}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"reasoning only"}]},` +
		`{"role":"user","content":null}]}`
	var request types.ClaudeRequest
	require.NoError(t, json.Unmarshal([]byte(raw), &request))
	provider := &OpenAIProvider{}
	messages := provider.convertMessages(&request)
	require.Len(t, messages, 5)
	assert.Equal(t, "system", messages[0].Role)
	assert.Equal(t, "fixture system", messages[0].Content)
	assert.Equal(t, "assistant", messages[1].Role)
	assert.Equal(t, "first\nsecond", messages[1].Content)
	assert.Equal(t, "first thought\nsecond thought", messages[1].ReasoningContent)
	require.Len(t, messages[1].ToolCalls, 1)
	assert.Equal(t, "toolu_fixture", messages[1].ToolCalls[0].ID)
	assert.Equal(t, "lookup", messages[1].ToolCalls[0].Function.Name)
	assert.JSONEq(t, `{"city":"Paris"}`, messages[1].ToolCalls[0].Function.Arguments)
	assert.Equal(t, "tool", messages[2].Role)
	assert.Equal(t, "toolu_fixture", messages[2].ToolCallID)
	assert.Equal(t, "plain result", messages[2].Content)
	assert.Equal(t, "toolu_other", messages[3].ToolCallID)
	result, ok := messages[3].Content.(string)
	require.True(t, ok)
	assert.JSONEq(t, `[{"type":"text","text":"structured result"}]`, result)
	assert.Nil(t, messages[4].Content)
	assert.Equal(t, "reasoning only", messages[4].ReasoningContent)
}

func TestOpenAIToolSchemaDropsUnsupportedMetadataAndKeepsValidation(t *testing.T) {
	const raw = `{"$schema":"fixture-schema","title":"fixture title","type":"object","additionalProperties":false,` +
		`"required":["value"],"properties":{"value":{"type":"array","items":[{"type":"string","format":"date-time","examples":["sample"]},` +
		`{"type":"number","format":"double"}]},"choice":{"anyOf":[{"type":"string","title":"choice"},null,false]}}}`
	const expected = `{"type":"object","required":["value"],"properties":{"value":{"type":"array","items":[{"type":"string"},` +
		`{"type":"number","format":"double"}]},"choice":{"anyOf":[{"type":"string"},null,false]}}}`
	var schema map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &schema))
	provider := &OpenAIProvider{}
	tools := provider.convertTools([]types.ClaudeTool{{Name: "fixture_tool", Description: "fixture description", InputSchema: schema}})
	require.Len(t, tools, 1)
	assert.Equal(t, "fixture_tool", tools[0].Function.Name)
	assert.Equal(t, "fixture description", tools[0].Function.Description)
	encoded, err := json.Marshal(tools[0].Function.Parameters)
	require.NoError(t, err)
	assert.JSONEq(t, expected, string(encoded))
	original, err := json.Marshal(schema)
	require.NoError(t, err)
	assert.JSONEq(t, raw, string(original))
}
