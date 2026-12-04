package utils

import (
	"slices"
	"testing"
)

func TestResponsesPromptPrefixUsesFirstUserTextAndExplicitInstructions(t *testing.T) {
	cases := []struct {
		req        map[string]any
		systemRole string
		system     []string
		user       []string
	}{
		{
			req: map[string]any{"instructions": "explicit", "input": []any{
				nil, map[string]any{"role": "developer", "content": "ignored"},
				map[string]any{"type": "function_call_output", "text": "tool result"},
				map[string]any{"role": " USER ", "text": " first prompt "},
				map[string]any{"role": "user", "text": "second prompt"},
			}},
			systemRole: "instructions", system: []string{"explicit"}, user: []string{"first prompt"},
		},
		{
			req: map[string]any{"input": []any{
				map[string]any{"role": "developer", "content": "developer instructions"},
				map[string]any{"type": "input_text", "text": " first roleless prompt "},
			}},
			systemRole: "developer", system: []string{"developer instructions"}, user: []string{"first roleless prompt"},
		},
		{
			req: map[string]any{"input": "   "}, systemRole: "instructions",
		},
		{
			req: map[string]any{"input": map[string]any{"text": "not a supported input shape"}}, systemRole: "instructions",
		},
	}
	for _, tc := range cases {
		role, system, user := responsesPromptPrefix(tc.req)
		if role != tc.systemRole || !slices.Equal(system, tc.system) || !slices.Equal(user, tc.user) {
			t.Fatalf("prefix of %+v returned %q %v %v; want %q %v %v", tc.req, role, system, user, tc.systemRole, tc.system, tc.user)
		}
	}
}
