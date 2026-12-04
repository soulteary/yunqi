package responses

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConvertedUsageNormalizationLeavesNonUsageFramesIntact(t *testing.T) {
	prefix := []string{
		": fixture keepalive",
		"data: {",
		`data: {"type":"response.in_progress"}`,
		`data: {"type":"response.completed","response":null}`,
		`data: {"type":"response.completed","response":{"id":"empty-usage"}}`,
	}
	const terminal = `data: {"type":"response.completed","response":{"id":"fixture","usage":{"input_tokens":6,"output_tokens":4,"total_tokens":1,"cache_read_input_tokens":-3}}}`
	wire := normalizeCompletedEventUsageToOpenAISemantics(strings.Join(append(prefix, terminal), "\n"))
	lines := strings.Split(wire, "\n")
	require.Len(t, lines, len(prefix)+1)
	assert.Equal(t, prefix, lines[:len(prefix)])
	assert.JSONEq(t, `{"type":"response.completed","response":{"id":"fixture","usage":{"input_tokens":6,"output_tokens":4,"total_tokens":10,"cache_read_input_tokens":-3}}}`,
		strings.TrimPrefix(lines[len(prefix)], "data: "))
}

func TestUsageRepairsEstimatesWithoutChangingAdjacentStreamEvents(t *testing.T) {
	const adjacent = `data: {"type":"response.output_text.delta","delta":"fixture visible text"}`
	const completion = `data: {"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":1}}}`
	const input = `{"model":"fixture-model","input":"Explain the design choices made in the fixture request."}`
	const output = "The design establishes a reproducible provider response and checks each documented contract."
	env := &config.EnvConfig{LogLevel: "debug", EnableResponseLogs: true}
	collected := responsesStreamUsage{OutputTokens: 1}

	patched := patchResponsesCompletedEventUsageWithLogTag("data: {\n"+adjacent+"\n"+completion+"\n\n",
		[]byte(input), output, &collected, env, "[fixture]", false)
	assert.Contains(t, patched, "data: {\n"+adjacent+"\n")
	assert.Greater(t, collected.InputTokens, 1)
	assert.Greater(t, collected.OutputTokens, 1)

	for _, line := range strings.Split(patched, "\n") {
		if !strings.Contains(line, "response.completed") {
			continue
		}
		var terminal struct {
			Response struct {
				Usage struct {
					Input  int `json:"input_tokens"`
					Output int `json:"output_tokens"`
					Total  int `json:"total_tokens"`
				} `json:"usage"`
			} `json:"response"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &terminal))
		assert.Equal(t, collected.InputTokens, terminal.Response.Usage.Input)
		assert.Equal(t, collected.OutputTokens, terminal.Response.Usage.Output)
		assert.Equal(t, collected.InputTokens+collected.OutputTokens, terminal.Response.Usage.Total)
		return
	}
	t.Fatal("usage patch lost the completed event")
}
