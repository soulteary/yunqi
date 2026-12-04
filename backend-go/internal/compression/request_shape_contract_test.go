package compression

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const compressedFixtureSummary = "--- PASS: TestFixture"

func noisyCompressionFixtureOutput(count int) string {
	return strings.Repeat("unstructured verbose fixture progress from the tool runner\n", count) + compressedFixtureSummary
}

func compressionFixtureBody(t *testing.T, messages ...map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model": "fixture-model", "system": "fixture system instructions", "nonce": int64(9007199254740993), "messages": messages,
	})
	require.NoError(t, err)
	return body
}

func compressionFixtureResult(id string, content any) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": content}
}

func TestRequestCompressionChangesOnlyHistoricalSingleTextToolResults(t *testing.T) {
	const image = `{"source":{"data":"aW1hZ2U=","media_type":"image/png","type":"base64"},"type":"image"}`
	noisy := noisyCompressionFixtureOutput(24)
	body := compressionFixtureBody(t,
		map[string]any{"role": "user", "content": []any{compressionFixtureResult("fixture-string", noisy)}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "fixture-array", "name": "fixture-tool", "input": map[string]any{"query": "keep fixture tool arguments"}},
		}},
		map[string]any{"role": "user", "content": []any{compressionFixtureResult("fixture-array", []any{
			json.RawMessage(image), map[string]any{"type": "text", "text": noisy, "cache_control": map[string]any{"type": "ephemeral"}},
		})}},
		map[string]any{"role": "user", "content": []any{compressionFixtureResult("fixture-final", noisy)}},
	)
	plan := Plan{Enabled: true, Level: LevelAggressive, MaxToolResults: 8, MaxBytesPerResult: 16 * 1024}
	result, err := CompressRequestBody(body, plan)
	require.NoError(t, err)
	require.True(t, result.Compressed)
	assert.True(t, result.FidelityPassed)
	assert.Equal(t, 2, result.FilterCount)
	assert.Equal(t, "rtk_filter", result.Technique)
	assert.Positive(t, result.SavingsPercent)
	assert.Less(t, result.CompressedTokens, result.OriginalTokens)
	assert.Equal(t, compressedFixtureSummary, gjson.GetBytes(result.Body, "messages.0.content.0.content").String())
	assert.Equal(t, compressedFixtureSummary, gjson.GetBytes(result.Body, "messages.2.content.0.content.1.text").String())
	assert.JSONEq(t, image, gjson.GetBytes(result.Body, "messages.2.content.0.content.0").Raw)
	assert.Equal(t, "ephemeral", gjson.GetBytes(result.Body, "messages.2.content.0.content.1.cache_control.type").String())
	assert.Equal(t, gjson.GetBytes(body, "messages.1").Raw, gjson.GetBytes(result.Body, "messages.1").Raw)
	assert.Equal(t, gjson.GetBytes(body, "messages.3").Raw, gjson.GetBytes(result.Body, "messages.3").Raw)
	assert.Equal(t, "fixture system instructions", gjson.GetBytes(result.Body, "system").String())
	assert.Equal(t, "9007199254740993", gjson.GetBytes(result.Body, "nonce").Raw)
}

func TestRequestCompressionHonorsByteAndResultBudgets(t *testing.T) {
	short := noisyCompressionFixtureOutput(3)
	long := noisyCompressionFixtureOutput(20)
	body := compressionFixtureBody(t,
		map[string]any{"role": "user", "content": []any{
			compressionFixtureResult("fixture-long", long), compressionFixtureResult("fixture-allowed", short), compressionFixtureResult("fixture-over-count", short),
		}},
		map[string]any{"role": "user", "content": "fixture current request"},
	)
	plan := Plan{Enabled: true, Level: LevelMinimal, MaxToolResults: 2, MaxBytesPerResult: len(short)}
	result, err := CompressRequestBody(body, plan)
	require.NoError(t, err)
	require.True(t, result.Compressed)
	assert.Equal(t, 1, result.FilterCount)
	assert.Equal(t, long, gjson.GetBytes(result.Body, "messages.0.content.0.content").String())
	assert.Equal(t, compressedFixtureSummary, gjson.GetBytes(result.Body, "messages.0.content.1.content").String())
	assert.Equal(t, short, gjson.GetBytes(result.Body, "messages.0.content.2.content").String())
}

func TestRequestCompressionKeepsIneligibleShapesAndFidelityFailuresIntact(t *testing.T) {
	noisy := noisyCompressionFixtureOutput(4)
	body := compressionFixtureBody(t,
		map[string]any{"role": "system", "content": []any{compressionFixtureResult("system-output", noisy)}},
		map[string]any{"role": "user"},
		map[string]any{"role": "user", "content": true},
		map[string]any{"role": "user", "content": []any{
			compressionFixtureResult("missing-text", nil), compressionFixtureResult("empty-text", ""),
			compressionFixtureResult("nontext", []any{map[string]any{"type": "image"}}),
			compressionFixtureResult("too-many-text-parts", []any{
				map[string]any{"type": "text", "text": noisy}, map[string]any{"type": "text", "text": "fixture second text"},
			}), compressionFixtureResult("protected-number", "fixture count 100045\n"+noisy),
		}},
		map[string]any{"role": "user", "content": "fixture current request"},
	)
	plan := Plan{Enabled: true, Level: LevelStandard, MaxToolResults: 20, MaxBytesPerResult: 8000}
	for _, raw := range [][]byte{body, []byte(`{"messages":{"unexpected":"shape"}}`), nil} {
		result, err := CompressRequestBody(raw, plan)
		require.NoError(t, err)
		assert.False(t, result.Compressed)
		assert.Equal(t, raw, result.Body)
	}
}
