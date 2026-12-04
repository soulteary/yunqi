package common

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesStreamFramesDistinguishActivityFromDelivery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		frames      []string
		activity    bool
		deliverable bool
	}{
		{
			name: "malformed frame followed by valid message part",
			frames: []string{
				`{broken`,
				`{"type":"response.content_part.added","part":{"type":"output_text","text":"   "}}`,
				`{"type":"response.content_part.done","part":{"type":"output_text","text":"final text"}}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "completed payload with reasoning and no assistant text",
			frames: []string{
				`{"type":"response.reasoning_summary_text.done","text":"reflection"}`,
				`{"type":"response.completed","response":{"output":[null,{"type":"reasoning","summary":[]}]}}`,
			},
			activity: true,
		},
		{
			name: "completed payload with a blank refusal field and compatible text",
			frames: []string{
				`{"type":"response.completed","response":{"output":[null,{"type":"message","content":[null,{"type":"refusal","refusal":" ","text":"not available"}]}]}}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "completed payload with only empty message parts",
			frames: []string{
				`{"type":"response.completed","response":{"output":[null,{"type":"message","content":[null,{"type":"text","text":"  "}]}]}}`,
			},
		},
		{
			name: "tool completion without text",
			frames: []string{
				`{"type":"response.function_call_arguments.done","arguments":"{}"}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "tool output on a newer event kind",
			frames: []string{
				`{"type":"response.custom_tool.output.completed","item":{"type":"custom_tool_call_output","output":"result"}}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "new tool event while the call is being assembled",
			frames: []string{
				`{"type":"response.custom_tool.queued","call_id":"call_pending"}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "non response event stays outside the tool fallback",
			frames: []string{
				`{"type":"gateway.heartbeat","call_id":"heartbeat","item":{"type":"function_call"}}`,
			},
		},
		{
			name: "reasoning item on an extension event stays activity only",
			frames: []string{
				`{"type":"response.reasoning_extension.updated","call_id":"trace","item":{"type":"reasoning"}}`,
			},
			activity: true,
		},
		{
			name: "checkpoint with encrypted compaction content",
			frames: []string{
				`{"type":"response.output_item.done","item":{"type":"compaction_summary","encrypted_content":"summary-checkpoint"}}`,
			},
			activity: true, deliverable: true,
		},
		{
			name: "whitespace refusal signals activity only",
			frames: []string{
				`{"type":"response.refusal.delta","delta":"   "}`,
			},
			activity: true,
		},
		{
			name: "completed refusal text counts as delivery",
			frames: []string{
				`{"type":"response.refusal.done","text":"not available"}`,
			},
			activity: true, deliverable: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sse strings.Builder
			sse.WriteString(": keep-alive\n\n")
			for _, frame := range tc.frames {
				sse.WriteString("data: " + frame + "\n\n")
			}
			sse.WriteString("data: [DONE]\n\n")
			event := sse.String()
			require.Equal(t, tc.activity, HasResponsesSemanticContent(event))
			require.Equal(t, tc.deliverable, HasResponsesDeliverableContent(event))
		})
	}
}
