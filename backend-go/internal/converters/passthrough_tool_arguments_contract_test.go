package converters

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesPassthroughRetainsOnlyCompleteEncryptedArgumentLists(t *testing.T) {
	raw, err := JSONToMap([]byte(`{"id":"fixture-response","output":[
		{"id":"valid","type":"function_call","name":"lookup","namespace":"notes","encrypted_function_args":["opaque-one","opaque-two"]},
		{"id":"mixed","type":"function_call","name":"lookup","encrypted_function_args":["opaque-one",12]},
		{"id":"empty","type":"function_call","name":"lookup","encrypted_function_args":[]},
		{"id":"scalar","type":"function_call","name":"lookup","encrypted_function_args":"opaque-one"},
		null]}`))
	require.NoError(t, err)
	result, err := (&ResponsesPassthroughConverter{}).FromProviderResponse(raw, "fixture-session")
	require.NoError(t, err)
	require.Len(t, result.Output, 4)
	require.Equal(t, "notes", result.Output[0].Namespace)
	require.Equal(t, []string{"opaque-one", "opaque-two"}, result.Output[0].EncryptedFunctionArgs)
	for _, item := range result.Output[1:] {
		require.Nil(t, item.EncryptedFunctionArgs, "item %s", item.ID)
	}
}
