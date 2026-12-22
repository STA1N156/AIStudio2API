package app

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

func TestEmptyRetryPreservesUsageOnError(t *testing.T) {
	request := aistudio.GenerateRequest{Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: []aistudio.Part{{Text: "question"}}}}}
	attempts := 0
	events, err := generateWithEmptyRetry(t.Context(), request, func(context.Context, aistudio.GenerateRequest) (<-chan aistudio.Event, error) {
		attempts++
		source := make(chan aistudio.Event, 2)
		source <- aistudio.Event{Kind: aistudio.EventUsage, Usage: &aistudio.Usage{InputTokens: 10, CachedTokens: 4, OutputTokens: 2, ReasoningTokens: 3, ToolTokens: 1, TotalTokens: 16}}
		if attempts == 1 {
			source <- aistudio.Event{Kind: aistudio.EventFinish, FinishReason: "stop"}
		} else {
			source <- aistudio.Event{Kind: aistudio.EventError, Err: io.ErrUnexpectedEOF}
		}
		close(source)
		return source, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []aistudio.Event
	for event := range events {
		got = append(got, event)
	}
	want := &aistudio.Usage{InputTokens: 20, CachedTokens: 8, OutputTokens: 4, ReasoningTokens: 6, ToolTokens: 2, TotalTokens: 32}
	if attempts != 2 || len(got) != 2 || got[0].Usage == nil || *got[0].Usage != *want || !errors.Is(got[1].Err, io.ErrUnexpectedEOF) {
		t.Fatalf("retry usage or error lost: attempts=%d, events=%+v", attempts, got)
	}
}
