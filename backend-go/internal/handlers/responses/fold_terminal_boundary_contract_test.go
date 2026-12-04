package responses

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesFoldStopsAtRoundBudgetOrOutsideReasoningWindow(t *testing.T) {
	for _, tc := range []struct {
		name, stopReason string
		reasoning        int
		wantRounds       int
	}{
		{name: "round budget", stopReason: "max_continue", reasoning: responsesFoldStep - 2, wantRounds: responsesFoldMaxContinue + 1},
		{name: "outside continuation window", stopReason: "tier_out_of_window",
			reasoning: (responsesFoldMaxN+1)*responsesFoldStep - 2, wantRounds: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			round := func(n int) *http.Response {
				id := fmt.Sprintf("fixture_%d", n)
				return responsesFoldTestResp(responsesFoldReasoningRound(id, tc.reasoning, fmt.Sprintf("fixture answer %d", n), true))
			}
			var events []map[string]interface{}
			seen := 1
			base := map[string]interface{}{"input": "fixture question", "include": "existing.detail"}
			result, err := runResponsesFold(base, round(1), func(next map[string]interface{}) (*http.Response, []byte, error) {
				seen++
				if seen > tc.wantRounds {
					return nil, nil, errors.New("unexpected extra continuation")
				}
				assert.Equal(t, []string{"existing.detail", responsesFoldEncryptedInclude}, next["include"])
				return round(seen), nil, nil
			}, func(event map[string]interface{}) error {
				events = append(events, event)
				return nil
			}, nil)
			require.NoError(t, err)
			require.Equal(t, tc.wantRounds, seen)
			require.NotEmpty(t, events)
			terminal := events[len(events)-1]
			assert.Equal(t, "response.completed", terminal["type"])
			response := mapFromInterface(terminal["response"])
			assert.Equal(t, tc.stopReason, mapFromInterface(response["metadata"])["proxy_stopped_reason"])
			assert.Equal(t, 100*tc.wantRounds, result.BilledUsage["input_tokens"])
			var deltas []string
			for _, event := range events {
				if event["type"] == "response.output_text.delta" {
					deltas = append(deltas, stringFromInterface(event["delta"]))
				}
			}
			assert.Equal(t, []string{fmt.Sprintf("fixture answer %d", tc.wantRounds)}, deltas)
			assert.Equal(t, "existing.detail", base["include"])
		})
	}
}

func TestResponsesFoldParsesMultilineIncompleteTerminalAndKeepsProviderReason(t *testing.T) {
	stream := strings.Join([]string{
		": fixture keepalive", "",
		"event: response.created",
		`data: {"response":{"id":"resp_fixture","status":"in_progress"}}`, "",
		"data: [DONE]", "",
		"event: response.incomplete",
		`data: {"response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}},`,
		`data: "usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16,"input_tokens_details":{"cached_tokens":4}}}`,
	}, "\r\n")
	var events []map[string]interface{}
	result, err := runResponsesFold(map[string]interface{}{}, responsesFoldTestResp(stream), nil, func(event map[string]interface{}) error {
		events = append(events, event)
		return nil
	}, nil)
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, "response.created", events[0]["type"])
	assert.Equal(t, "response.incomplete", events[1]["type"])
	response := mapFromInterface(events[1]["response"])
	assert.Equal(t, "resp_fixture", response["id"])
	assert.Equal(t, "incomplete", response["status"])
	assert.Equal(t, map[string]interface{}{"reason": "max_output_tokens"}, response["incomplete_details"])
	assert.Equal(t, 4, mapFromInterface(result.BilledUsage["input_tokens_details"])["cached_tokens"])
	assert.Equal(t, 16, result.BilledUsage["total_tokens"])
}
