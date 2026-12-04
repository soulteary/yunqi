package common

import (
	"fmt"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/providers"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStreamUsageDetectsMissingCountersAndCacheDurations(t *testing.T) {
	for _, tc := range []struct {
		name, payload, ttl string
		five, hour         int
	}{
		{"short cache", `{"usage":{"input_tokens":null,"output_tokens":1,"cache_creation_5m_input_tokens":3}}`, "5m", 3, 0},
		{"long cache", `{"message":{"usage":{"input_tokens":null,"output_tokens":1,"cache_creation_1h_input_tokens":4}}}`, "1h", 0, 4},
		{"mixed cache", `{"usage":{"input_tokens":null,"output_tokens":1,"cache_creation_5m_input_tokens":3,"cache_creation_1h_input_tokens":4}}`, "mixed", 3, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := ": keepalive\ndata: [DONE]\ndata: " + tc.payload + "\n\n"
			hasUsage, needsInput, needsOutput, usage := CheckEventUsageStatus(event, true)
			assert.True(t, HasEventWithUsage(event))
			assert.True(t, hasUsage)
			assert.True(t, needsInput)
			assert.True(t, needsOutput)
			assert.Equal(t, tc.ttl, usage.CacheTTL)
			assert.Equal(t, tc.five, usage.CacheCreation5mInputTokens)
			assert.Equal(t, tc.hour, usage.CacheCreation1hInputTokens)
		})
	}
}

func TestStreamUsagePatchingPreservesReportedCacheReads(t *testing.T) {
	for _, tc := range []struct {
		name, payload, location string
		readTokens              int
	}{
		{"infer when missing at top level", `{"usage":{"input_tokens":1,"output_tokens":1}}`, "usage", 42},
		{"infer when missing in message", `{"message":{"usage":{"input_tokens":1,"output_tokens":1}}}`, "message.usage", 42},
		{"preserve explicit read count", `{"usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":7}}`, "usage", 7},
		{"preserve explicit nested zero", `{"message":{"usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":0}}}`, "message.usage", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ": keepalive\ndata: [DONE]\ndata: " + tc.payload + "\n\n"
			got := PatchTokensInEventWithCache(input, 50, 8, 42, true, true, false)
			assert.Contains(t, got, ": keepalive\n")
			assert.Contains(t, got, "data: [DONE]\n")
			usage := usageContractData(t, got).Get(tc.location)
			require.True(t, usage.Get("cache_read_input_tokens").Exists())
			assert.EqualValues(t, tc.readTokens, usage.Get("cache_read_input_tokens").Int())
			assert.EqualValues(t, 1, usage.Get("input_tokens").Int())
			assert.EqualValues(t, 8, usage.Get("output_tokens").Int())
		})
	}
}

func TestStreamUsageLowQualityReplacesOnlySignificantDeviations(t *testing.T) {
	for _, tc := range []struct{ input, output, wantInput, wantOutput int }{
		{120, 60, 100, 50},
		{104, 52, 104, 52},
	} {
		event := fmt.Sprintf("data: {\"usage\":{\"input_tokens\":%d,\"output_tokens\":%d}}\n\n", tc.input, tc.output)
		patched := PatchTokensInEvent(event, 100, 50, false, true, true)
		got := usageContractData(t, patched).Get("usage")
		assert.EqualValues(t, tc.wantInput, got.Get("input_tokens").Int())
		assert.EqualValues(t, tc.wantOutput, got.Get("output_tokens").Int())
	}
}

func TestStreamUsageMarksPromptTotalsForMatchingProviders(t *testing.T) {
	for _, tc := range []struct {
		provider providers.Provider
		total    int
	}{
		{&providers.ResponsesProvider{}, 12},
		{&providers.OpenAIProvider{}, 12},
		{&providers.ClaudeProvider{}, 0},
	} {
		usage := &types.Usage{InputTokens: 12, OutputTokens: 4}
		assert.Same(t, usage, annotatePromptTokensTotalForProvider(tc.provider, usage))
		assert.Equal(t, tc.total, usage.PromptTokensTotal)
		assert.Nil(t, annotatePromptTokensTotalForProvider(tc.provider, nil))
	}
}

func usageContractData(t *testing.T, event string) gjson.Result {
	t.Helper()
	for _, line := range strings.Split(event, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if ok && gjson.Valid(payload) {
			return gjson.Parse(payload)
		}
	}
	t.Fatalf("missing valid data frame: %q", event)
	return gjson.Result{}
}
