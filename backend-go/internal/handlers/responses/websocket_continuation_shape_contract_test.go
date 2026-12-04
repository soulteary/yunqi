package responses

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebSocketContinuationPreservesProviderCursorForInvalidInputShapes(t *testing.T) {
	cache := responsesWebSocketContinuation{id: "fixture-cursor", history: []json.RawMessage{
		json.RawMessage(`{"type":"message","role":"user","content":"original fixture turn"}`),
	}}
	for _, request := range []string{
		`{"input":`,
		`{"previous_response_id":"fixture-cursor","input":{"type":"message"}}`,
		`{"previous_response_id":123,"input":[]}`,
	} {
		data := []byte(request)
		out, items, replayable := cache.prepare(data)
		assert.False(t, replayable)
		assert.Nil(t, items)
		assert.Equal(t, data, out)
	}
	replay, items, ok := cache.prepare([]byte(`{"previous_response_id":"fixture-cursor","input":null}`))
	require.True(t, ok)
	require.Len(t, items, 1)
	assert.JSONEq(t, `{"input":[{"type":"message","role":"user","content":"original fixture turn"}]}`, string(replay))
}

func TestWebSocketContinuationOnlyReplaysCompleteOutput(t *testing.T) {
	var cache responsesWebSocketContinuation
	var snapshot responsesWebSocketTurn
	snapshot.observe(`{"type":"response.output_item.done","item":{"type":"message","content":"unindexed complete message"}}`)
	snapshot.observe(`{"type":"response.completed","response":{"id":"first","output":null}}`)
	require.True(t, snapshot.completed)
	cache.record(nil, true, &snapshot)
	cache.record(nil, true, nil)
	var pending responsesWebSocketTurn
	pending.observe(`{"type":"response.completed","response":[]}`)
	pending.observe(`{"type":`)
	cache.record(nil, true, &pending)
	_, items, ok := cache.prepare([]byte(`{"previous_response_id":"first"}`))
	require.True(t, ok)
	require.Len(t, items, 1)
	assert.JSONEq(t, `{"type":"message","content":"unindexed complete message"}`, string(items[0]))

	var complete responsesWebSocketTurn
	complete.observe(`{"type":"response.output_text.delta","delta":"fragment"}`)
	complete.observe(`{"type":"response.completed","response":{"id":"second","status":"completed","output":[{"type":"message","content":"full snapshot"}]}}`)
	cache.record(nil, true, &complete)
	_, items, ok = cache.prepare([]byte(`{"previous_response_id":"second"}`))
	require.True(t, ok)
	require.Len(t, items, 1)
	assert.JSONEq(t, `{"type":"message","content":"full snapshot"}`, string(items[0]))

	var invalid responsesWebSocketTurn
	invalid.observe(`{"type":"response.completed","response":{"id":"third","output":{}}}`)
	cache.record(nil, true, &invalid)
	out, items, ok := cache.prepare([]byte(`{"previous_response_id":"third","input":"continue"}`))
	assert.False(t, ok)
	assert.Nil(t, items)
	assert.JSONEq(t, `{"previous_response_id":"third","input":"continue"}`, string(out))
}

func TestWebSocketHistoryParserRejectsTruncatedArrays(t *testing.T) {
	for _, partial := range []string{`[`, `[{"type":"message"}, {"type":`} {
		_, ok := webSocketRawItems(json.RawMessage(partial))
		assert.False(t, ok)
	}
}
