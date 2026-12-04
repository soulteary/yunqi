package common

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSharedRequestCompressionRespectsRouteAndOptOut(t *testing.T) {
	const problem = "Error: fixture operation failed"
	const lastTurn = "fixture final user message"
	history := strings.Repeat("fixture diagnostic detail\n", 120) + problem
	encoded, err := json.Marshal(history)
	require.NoError(t, err)
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"fixture-tool","content":` + string(encoded) + `}]},{"role":"user","content":"` + lastTurn + `"}]}`)

	for _, tc := range []struct {
		name, scenario, optOut string
		kind                   scheduler.ChannelKind
		wantCompression        bool
	}{
		{name: "default settings", kind: scheduler.ChannelKindMessages},
		{name: "enabled scenario", kind: scheduler.ChannelKindMessages, scenario: "batch_cheap", wantCompression: true},
		{name: "explicit opt out", kind: scheduler.ChannelKindMessages, scenario: "batch_cheap", optOut: "off"},
		{name: "nonconversational route", kind: scheduler.ChannelKindImages, scenario: "batch_cheap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/fixture", nil)
			if tc.optOut != "" {
				request.Header.Set(CompressionHeader, tc.optOut)
			}
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, request)
			result := ApplyRequestCompression(c, body, tc.kind, tc.scenario, false, false)
			stats := GetCompressionContext(c)
			if !tc.wantCompression {
				assert.Equal(t, body, result)
				assert.Nil(t, stats)
				return
			}
			require.NotNil(t, stats)
			assert.True(t, stats.Compressed)
			assert.Positive(t, stats.SavingsPercent)
			assert.Less(t, stats.CompressedTokens, stats.OriginalTokens)
			toolResult := gjson.GetBytes(result, "messages.0.content.0.content").String()
			assert.Less(t, len(toolResult), len(history))
			assert.Contains(t, toolResult, problem)
			assert.Equal(t, "fixture-tool", gjson.GetBytes(result, "messages.0.content.0.tool_use_id").String())
			assert.Equal(t, lastTurn, gjson.GetBytes(result, "messages.1.content").String())
		})
	}
}

func TestSharedRequestCompressionLeavesInvalidInputIntact(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	assert.Empty(t, ApplyRequestCompression(c, nil, scheduler.ChannelKindChat, "batch_cheap", false, false))
	body := []byte(`{"messages":`)
	assert.Equal(t, body, ApplyRequestCompression(c, body, scheduler.ChannelKindChat, "batch_cheap", false, false))
	assert.Nil(t, GetCompressionContext(c))
}
