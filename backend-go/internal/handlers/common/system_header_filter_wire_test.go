package common

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/providers"
	"github.com/stretchr/testify/require"
)

func TestSystemHeaderFilterPreservesUntouchedJSONNumbers(t *testing.T) {
	body := []byte(`{
		"model":"fixture",
		"system":[
			{"type":"text","text":"x-anthropic-billing-header: fixture"},
			{"type":"text","text":"Keep the fixture instruction.","extensions":{"counter":9007199254740997}}
		],
		"metadata":{"requestId":9007199254740993},
		"tools":[{"input_schema":{"const":9007199254740995}}]
	}`)
	filtered, modified := applySystemHeaderFilterToBody(body, providers.LevelAllCCHeaders)
	require.True(t, modified)
	require.NotContains(t, string(filtered), "billing-header")
	var request map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(filtered, &request))
	require.Contains(t, string(request["system"]), "Keep the fixture instruction.")
	require.Contains(t, string(request["system"]), "9007199254740997")
	require.Contains(t, string(request["metadata"]), "9007199254740993")
	require.Contains(t, string(request["tools"]), "9007199254740995")
}

func TestSystemHeaderFilterLeavesUnsupportedAndInvalidBodiesUnchanged(t *testing.T) {
	for _, input := range []string{
		"null", `{"system":null}`, `{"model":"fixture"}`, `{"system":"legacy instruction"}`,
		`{"system":[{"type":"text","text":"normal instruction"}]}`, `{"system":[`,
		`{"system":[{"text":"x-anthropic-billing-header: fixture"}]} {}`,
	} {
		got, modified := applySystemHeaderFilterToBody([]byte(input), providers.LevelAllCCHeaders)
		require.False(t, modified, input)
		require.Equal(t, input, string(got))
	}

	input := `{"system":[{"text":"x-anthropic-billing-header: fixture"}]}`
	got, modified := applySystemHeaderFilterToBody([]byte(input), providers.LevelNoFilter)
	require.False(t, modified)
	require.Equal(t, input, string(got))
}
