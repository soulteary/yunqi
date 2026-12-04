package common

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMessageStartRepairPreservesProviderDataAndEventShape(t *testing.T) {
	const frame = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"\",\"model\":\"provider-fixture\",\"usage\":{\"input_tokens\":15}}}\n\n"
	patched := PatchMessageStartEvent(frame, "requested-fixture", true, true)
	require.True(t, strings.HasPrefix(patched, "event: message_start\n"))
	assert.Equal(t, 1, strings.Count(patched, "data: "))
	payload := fixtureSingleEventPayload(t, patched)
	id := gjson.Get(payload, "message.id").String()
	require.True(t, strings.HasPrefix(id, "msg_"))
	_, err := uuid.Parse(strings.TrimPrefix(id, "msg_"))
	require.NoError(t, err)
	assert.Equal(t, "requested-fixture", gjson.Get(payload, "message.model").String())
	assert.Equal(t, int64(15), gjson.Get(payload, "message.usage.input_tokens").Int())

	const upstreamFrame = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"model\":\"provider-fixture\"}}\n\n"
	for _, tc := range []struct {
		model   string
		rewrite bool
	}{
		{model: "requested-fixture", rewrite: false},
		{model: "", rewrite: true},
	} {
		payload := fixtureSingleEventPayload(t, PatchMessageStartEvent(upstreamFrame, tc.model, tc.rewrite, false))
		assert.Equal(t, "msg_fixture", gjson.Get(payload, "message.id").String())
		assert.Equal(t, "provider-fixture", gjson.Get(payload, "message.model").String())
	}
}

func TestMessageStartRepairLeavesUnrelatedOrInvalidDataLinesAlone(t *testing.T) {
	const delta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{}}\n\n"
	assert.Equal(t, delta, PatchMessageStartEvent(delta, "requested-fixture", true, true))
	for _, line := range []string{
		`data: {"type":"message_start",`,
		`data: {"type":"message_start","message":null}`,
	} {
		patched := PatchMessageStartEvent("event: message_start\n"+line+"\n\n", "requested-fixture", true, true)
		assert.Contains(t, patched, "\n"+line+"\n")
	}
}

func TestMessageDeltaUsageNeverInsertsNegativeCounters(t *testing.T) {
	const frame = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":null}\n\n"
	payload := fixtureSingleEventPayload(t, EnsureMessageDeltaUsage(frame, -7, -9))
	assert.Equal(t, "{\"input_tokens\":0,\"output_tokens\":0}", gjson.Get(payload, "usage").Raw)
	assert.Equal(t, "end_turn", gjson.Get(payload, "delta.stop_reason").String())
}

func fixtureSingleEventPayload(t *testing.T, frame string) string {
	t.Helper()
	for _, line := range strings.Split(frame, "\n") {
		if payload, ok := strings.CutPrefix(line, "data: "); ok {
			require.True(t, gjson.Valid(payload))
			return payload
		}
	}
	t.Fatal("missing SSE payload")
	return ""
}
