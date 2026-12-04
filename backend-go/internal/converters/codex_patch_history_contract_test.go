package converters

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPatchToolHistoryPreservesOrderedFileOperations(t *testing.T) {
	ctx := BuildCodexToolContext([]map[string]interface{}{{"type": "custom", "name": "apply_patch"}})
	const patch = `*** Begin Patch
*** Add File: docs/new.md
+# Notes
+
+New section.
*** Delete File: docs/old.md
*** Update File: docs/draft.md
*** Move to: docs/guide.md
@@ Intro
 # Guide
-Draft text
+Published text
@@
-Deprecated warning
+Current warning
*** End Patch`
	name, arguments := BuildCustomToolCallHistoryArguments(ctx, "apply_patch", patch)
	require.Equal(t, "apply_patch_batch", name)
	var batch ApplyPatchProxyInput
	require.NoError(t, json.Unmarshal([]byte(arguments), &batch))
	require.Equal(t, []ApplyPatchOperation{
		{Type: "add_file", Path: "docs/new.md", Content: "# Notes\n\nNew section.\n"},
		{Type: "delete_file", Path: "docs/old.md"},
		{Type: "update_file", Path: "docs/draft.md", MoveTo: "docs/guide.md", Hunks: []ApplyPatchHunk{
			{Context: "Intro", Lines: []ApplyPatchLineOp{
				{Op: "context", Text: "# Guide"},
				{Op: "remove", Text: "Draft text"},
				{Op: "add", Text: "Published text"},
			}},
			{Lines: []ApplyPatchLineOp{
				{Op: "remove", Text: "Deprecated warning"},
				{Op: "add", Text: "Current warning"},
			}},
		}},
	}, batch.Operations)
	require.Equal(t, patch, ReconstructCustomToolCallInput(ctx, name, arguments))
	name, arguments = BuildCustomToolCallHistoryArguments(ctx, "apply_patch", strings.ReplaceAll(patch, "\n", "\r\n"))
	require.Equal(t, "apply_patch_batch", name)
	require.Equal(t, patch, ReconstructCustomToolCallInput(ctx, name, arguments))
}

func TestPatchToolHistorySelectsSingleOperationProxy(t *testing.T) {
	ctx := BuildCodexToolContext([]map[string]interface{}{{"type": "custom", "name": "apply_patch"}})
	for _, tc := range []struct {
		name, operation, expected string
	}{
		{"add_file", "*** Add File: docs/empty.md", `{"path":"docs/empty.md","content":""}`},
		{"delete_file", "*** Delete File: docs/old.md", `{"path":"docs/old.md"}`},
		{"update_file", "*** Update File: docs/guide.md\n@@ Title\n-Old\n+New", `{"path":"docs/guide.md","hunks":[{"context":"Title","lines":[{"op":"remove","text":"Old"},{"op":"add","text":"New"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := "*** Begin Patch\n" + tc.operation + "\n*** End Patch"
			name, arguments := BuildCustomToolCallHistoryArguments(ctx, "apply_patch", patch)
			require.Equal(t, "apply_patch_"+tc.name, name)
			require.JSONEq(t, tc.expected, arguments)
			require.Equal(t, patch, ReconstructCustomToolCallInput(ctx, name, arguments))
		})
	}
}

func TestPatchToolReplacementUsesOuterPathWithNestedContent(t *testing.T) {
	ctx := BuildCodexToolContext([]map[string]interface{}{{"type": "custom", "name": "apply_patch"}})
	const arguments = `{"path":"docs/index.md","input":"{\"path\":\"docs/ignored.md\",\"content\":\"# Index\\n\"}"}`
	const want = `*** Begin Patch
*** Delete File: docs/index.md
*** Add File: docs/index.md
+# Index
*** End Patch`
	require.Equal(t, want, ReconstructCustomToolCallInput(ctx, "apply_patch_replace_file", arguments))
}
