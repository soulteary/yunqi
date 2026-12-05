package common

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRequestLogContextCarriesAgentSnapshotToTheUpstreamRequest(t *testing.T) {
	SetRequestLogContextWithAgent(nil, "fixture-ignored", 1, nil)
	require.Empty(t, SessionIDFromFiber(nil))
	require.Empty(t, RequestLogTag(nil))
	require.Empty(t, requestLogTagFromRequest(nil))
	require.Nil(t, WithRequestLogContext(nil, nil))
	original := httptest.NewRequest(http.MethodPost, "/fixture", nil)
	require.Same(t, original, WithRequestLogContext(original, nil))

	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	httpbridge.SetValue(ctx, requestLogContextKey, "fixture-wrong-context-type")
	require.Same(t, original, WithRequestLogContext(original, ctx))
	require.Empty(t, RequestLogTag(ctx))
	SetRequestLogContext(ctx, "", 0)
	require.Empty(t, RequestLogTag(ctx))

	const session = "fixture-session-8053"
	agent := &types.AgentContext{AgentRole: "subagent", ParentThreadID: "fixture-parent", Confidence: "exact"}
	SetRequestLogContextWithAgent(ctx, "  "+session+"  ", 3, agent)
	require.Equal(t, session, SessionIDFromFiber(ctx))
	sessionID, round, role, ok := RequestConversationContextFromFiber(ctx)
	require.True(t, ok)
	require.Equal(t, session, sessionID)
	require.Equal(t, 3, round)
	require.Equal(t, "subagent", role)
	snapshot := AgentContextFromFiber(ctx)
	require.NotSame(t, agent, snapshot)
	require.Equal(t, agent, snapshot)
	snapshot.ParentThreadID = "fixture-changed"
	require.Equal(t, "fixture-parent", AgentContextFromFiber(ctx).ParentThreadID)

	upstream := WithRequestLogContext(original, ctx)
	require.NotSame(t, original, upstream)
	require.Empty(t, requestLogTagFromRequest(original))
	tag := RequestLogTag(ctx)
	require.NotContains(t, tag, session)
	require.Contains(t, tag, "round=3")
	require.Equal(t, tag, requestLogTagFromRequest(upstream))
	require.Equal(t, tag+" plain message", taggedFormat("plain message", tag))
	require.Equal(t, "plain message", taggedFormat("plain message", ""))
}

func TestToolArgumentValidationDistinguishesMissingRequiredDataAndTypedPayloads(t *testing.T) {
	for _, test := range []struct {
		name, tool string
		args       any
		malformed  bool
	}{
		{"typed empty array", "read", []any{}, true},
		{"typed populated array", "read", []any{"fixture"}, false},
		{"typed record", "read", struct{ Path string }{Path: "fixture-input"}, false},
		{"typed empty object", "read", struct{}{}, true},
		{"unserializable argument", "read", make(chan int), true},
		{"no required arguments for custom tool", "fixture-tool", []any{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.malformed, isMalformedNamedToolArguments(test.tool, test.args))
		})
	}
}

func TestChatEmptyResponseRetainsUnrecognizedToolPayloads(t *testing.T) {
	choice := map[string]any{"message": map[string]any{"tool_calls": []any{"fixture-unrecognized-tool-payload"}}}
	require.False(t, IsChatResponseEmpty(map[string]any{"choices": []any{choice}}))
	choice = map[string]any{"message": map[string]any{
		"tool_calls": []any{map[string]any{"function": map[string]any{"name": "read", "arguments": []any{}}}},
	}}
	require.True(t, IsChatResponseEmpty(map[string]any{"choices": []any{choice}}))
}
