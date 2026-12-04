package converters

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeSearchAttributionDetectsNestedCitationsAndSearchBlocks(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       bool
	}{
		{"nested citation", `{"content":[null,{"type":"text","citations":[{"source":"kb://fixture"}]}]}`, true},
		{"search result", `{"content":[{"type":"search_result"}]}`, true},
		{"hosted tool result", `{"content":[{"type":"web_search_tool_result"}]}`, true},
		{"ordinary text and an empty citation array", `{"content":[{"type":"text","citations":[]},{"type":"tool_result","content":"fixture"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := JSONToMap([]byte(tc.wire))
			require.NoError(t, err)
			require.Equal(t, tc.want, HasClaudeSearchAttribution(wire))
		})
	}
}

func TestClaudeCitationTextPreservesNestedExcerptsAndOmitsPrivateProviderMetadata(t *testing.T) {
	citation, err := JSONToMap([]byte(`{"source":"kb://fixture","title":"Release notes","content":[null,{"text":""},{"text":"First excerpt"},{"text":"Second excerpt"}],"encrypted_content":"opaque fixture"}`))
	require.NoError(t, err)
	require.Equal(t, "\n[Search source: Release notes]\nSource: kb://fixture\nCited text: First excerpt\nSecond excerpt\n", ClaudeCitationSourceText(citation))
	delete(citation, "source")
	require.Empty(t, ClaudeCitationSourceText(citation))
}
