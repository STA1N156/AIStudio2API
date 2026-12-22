package aistudio

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

func TestMissingRequiredToolCallError(t *testing.T) {
	for _, text := range []string{"", "already visible"} {
		t.Run(text, func(t *testing.T) {
			source := make(chan Event, 2)
			if text != "" {
				source <- Event{Kind: EventText, Text: text}
			}
			source <- Event{Kind: EventFinish, FinishReason: "stop", ResponseID: "response-1"}
			close(source)
			contract := &toolContract{required: true}
			var event Event
			for event = range contract.forward(context.Background(), source) {
			}
			var required RequiredToolCallError
			if event.Kind != EventError || !errors.As(event.Err, &required) || required.HTTPStatus() != 400 || required.Error() != EmptyModelOutputMessage {
				t.Fatalf("unexpected required-tool error: %+v", event)
			}
		})
	}
}

func TestInternalReplyToolTextFallback(t *testing.T) {
	text := Event{Kind: EventText, Text: "visible answer"}
	finish := Event{Kind: EventFinish, FinishReason: "stop", ResponseID: "response-1"}
	partial := Event{Kind: EventToolCallDelta, FunctionCall: &FunctionCall{ID: "reply-1", Name: "output_reply"}, Text: "partial"}
	lookup := Event{Kind: EventToolCall, FunctionCall: &FunctionCall{ID: "lookup-1", Name: "lookup", Arguments: json.RawMessage(`{"query":"test"}`)}}
	for _, test := range []struct {
		name     string
		body     []Event
		end      Event
		fallback bool
		complete bool
	}{
		{"plain answer", []Event{text}, finish, true, true},
		{"stop sequence", []Event{text}, Event{Kind: EventFinish, FinishReason: "stop_sequence"}, true, true},
		{"client required", []Event{text}, finish, false, false},
		{"empty", nil, finish, true, false},
		{"whitespace", []Event{{Kind: EventText, Text: " \n"}}, finish, true, false},
		{"reasoning only", []Event{{Kind: EventReasoning, Text: "thinking"}}, finish, true, false},
		{"incomplete reply tool", []Event{text, partial}, finish, true, false},
		{"length limit", []Event{text}, Event{Kind: EventFinish, FinishReason: "max_tokens"}, true, false},
		{"network error", []Event{text}, Event{Kind: EventError, Err: io.ErrUnexpectedEOF}, true, false},
		{"policy error", []Event{text}, Event{Kind: EventError, Err: &ContentPolicyError{Reason: "prohibited_content"}}, true, false},
		{"client tool", []Event{lookup}, finish, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := make(chan Event, len(test.body)+2)
			for _, event := range test.body {
				source <- event
			}
			usage := &Usage{InputTokens: 100, CachedTokens: 40, OutputTokens: 10, ReasoningTokens: 20, TotalTokens: 130}
			source <- Event{Kind: EventUsage, Usage: usage}
			source <- test.end
			close(source)
			contract := &toolContract{required: true, textFallback: test.fallback, names: map[string]bool{"lookup": true, "output_reply": true}}
			var got []Event
			for event := range contract.forward(t.Context(), source) {
				got = append(got, event)
			}
			last := got[len(got)-1]
			if (last.Kind == EventFinish) != test.complete {
				t.Fatalf("unexpected ending: %+v", last)
			}
			if test.end.Err != nil && !errors.Is(last.Err, test.end.Err) {
				t.Fatalf("real error changed: %v", last.Err)
			}
			if got[len(got)-2].Usage != usage {
				t.Fatal("final usage lost or changed")
			}
			if test.complete && (last.FinishReason != test.end.FinishReason || last.ResponseID != test.end.ResponseID) {
				t.Fatal("finish metadata changed")
			}
			if test.name == "client tool" && (got[0].FunctionCall != lookup.FunctionCall || got[0].Kind != EventToolCall) {
				t.Fatal("client tool was changed")
			}
		})
	}
}
