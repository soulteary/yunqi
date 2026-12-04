package responses

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestResponsesFoldEndsIncompleteWhenUpstreamStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.Reader
		want string
	}{
		{"EOF", strings.NewReader("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fold\"}}\n\n"), "upstream_eof"},
		{"read error", iotest.ErrReader(errors.New("upstream connection closed")), "upstream_error"},
		{"invalid SSE", strings.NewReader("event: response.output_text.delta\ndata: invalid json\n\n"), "upstream_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &foldCloseTrackingBody{Reader: tc.body}
			var events []map[string]interface{}
			_, err := runResponsesFold(map[string]interface{}{"input": "Write the handover."}, &http.Response{Body: body},
				func(map[string]interface{}) (*http.Response, []byte, error) {
					t.Error("unterminated upstream response attempted a continuation")
					return nil, nil, errors.New("unexpected continuation")
				}, func(event map[string]interface{}) error {
					events = append(events, event)
					return nil
				}, nil)
			if err != nil || !body.closed {
				t.Fatalf("interrupted fold = %v, upstream closed=%t", err, body.closed)
			}
			assertFoldIncomplete(t, events, tc.want)
		})
	}
}

type foldCloseTrackingBody struct {
	io.Reader
	closed bool
}

func (b *foldCloseTrackingBody) Close() error {
	b.closed = true
	return nil
}

func TestResponsesFoldContinuationFailureRetainsBilledUsage(t *testing.T) {
	firstRound := responsesFoldTestResp(responsesFoldReasoningRound("rs_pending", responsesFoldStep-2, "interim answer", true))
	var events []map[string]interface{}
	requests := 0
	result, err := runResponsesFold(map[string]interface{}{"input": "Write the handover."}, firstRound,
		func(body map[string]interface{}) (*http.Response, []byte, error) {
			requests++
			if include, _ := body["include"].([]string); !slices.Contains(include, responsesFoldEncryptedInclude) {
				t.Errorf("continuation options = %+v", body)
			}
			return nil, nil, errors.New("continuation unavailable")
		}, func(event map[string]interface{}) error {
			events = append(events, event)
			return nil
		}, nil)
	if err != nil || requests != 1 {
		t.Fatalf("continuation failure = %v, continuation requests=%d", err, requests)
	}
	assertFoldIncomplete(t, events, "upstream_error")
	if billed := intFromInterfaceDefault(result.BilledUsage["total_tokens"]); billed <= 0 {
		t.Fatalf("successful first round billing was lost: %+v", result.BilledUsage)
	}
	for _, event := range events {
		if event["type"] == "response.output_text.delta" {
			t.Fatalf("abandoned first round released its interim answer: %+v", event)
		}
	}
}

func assertFoldIncomplete(t *testing.T, events []map[string]interface{}, wantReason string) {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("interrupted fold did not emit any event")
	}
	terminal := events[len(events)-1]
	response := mapFromInterface(terminal["response"])
	details := mapFromInterface(response["incomplete_details"])
	if terminal["type"] != "response.incomplete" || response["status"] != "incomplete" || details["reason"] != wantReason {
		t.Fatalf("terminal event = %+v, want incomplete with reason %s", terminal, wantReason)
	}
}

func TestResponsesFoldClosesUpstreamWhenEmitterFails(t *testing.T) {
	for _, eventType := range []string{"response.created", "response.output_item.added", "response.reasoning_summary_text.delta", "response.completed"} {
		t.Run(eventType, func(t *testing.T) {
			const stream = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fold\"}}\n\n" +
				"data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"reasoning\"}}\n\n" +
				"data: {\"type\":\"response.reasoning_summary_text.delta\",\"output_index\":0,\"delta\":\"Summary\"}\n\n" +
				"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
			body := &foldCloseTrackingBody{Reader: strings.NewReader(stream)}
			emitError := errors.New("response writer disconnected")
			_, err := runResponsesFold(map[string]interface{}{}, &http.Response{Body: body}, nil, func(event map[string]interface{}) error {
				if event["type"] == eventType {
					return emitError
				}
				return nil
			}, nil)
			if !errors.Is(err, emitError) || !body.closed {
				t.Fatalf("emitter failure = %v, upstream closed=%t", err, body.closed)
			}
		})
	}
}
