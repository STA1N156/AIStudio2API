package app

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

func TestUpgradePreservesAntiTruncationAndThinking(t *testing.T) {
	budget := int64(8192)
	request := aistudio.GenerateRequest{
		Model: "抗截断/gemini-4-carbon-high", System: []string{"Keep the original instructions."},
		Config:   aistudio.GenerationConfig{ThinkingBudget: &budget},
		Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: []aistudio.Part{{Text: "Keep the original input."}}}},
	}
	if !prepareAntiTruncation(&request) || request.System[0] != "Keep the original instructions." {
		t.Fatal("anti-truncation removed original instructions")
	}
	model, cfg, err := aistudio.ApplyModelSuffix(request.Model, request.Config)
	if err != nil || model != "gemini-4-carbon" || cfg.ThinkingBudget == nil || *cfg.ThinkingBudget != budget {
		t.Fatalf("client thinking setting changed: %s %+v %v", model, cfg, err)
	}
	if !request.InternalReplyTool || !request.Tools.ToolConfig.StreamReplyArguments || request.Tools.Functions[0].Name != replyToolName {
		t.Fatal("streaming anti-truncation tool missing")
	}
	for _, suffix := range []string{"-xhigh", "(8192)", "-medium", "-low"} {
		if _, _, err := aistudio.ApplyModelSuffix("gemini-4-carbon"+suffix, aistudio.GenerationConfig{}); err != nil {
			t.Fatalf("thinking suffix %s: %v", suffix, err)
		}
	}
}

func TestAntiTruncationToolSelection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config aistudio.ToolConfig
	}{
		{"required", aistudio.ToolConfig{Mode: "required"}},
		{"none", aistudio.ToolConfig{Mode: "none"}},
		{"named", aistudio.ToolConfig{Mode: "required", AllowedFunctionNames: []string{"view_image"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := aistudio.FunctionDeclaration{Name: "view_image", Description: "Read an image"}
			request := aistudio.GenerateRequest{
				Model: antiTruncationPrefix + "gemini-4-carbon",
				Tools: aistudio.Tools{Functions: []aistudio.FunctionDeclaration{viewer}, ToolConfig: tc.config},
			}
			if !prepareAntiTruncation(&request) {
				t.Fatal("reply tool was not injected")
			}
			tools := request.Tools
			if len(tools.Functions) != 2 || !reflect.DeepEqual(tools.Functions[0], viewer) || tools.Functions[1].Name != replyToolName {
				t.Fatalf("expected original tool and reply tool, got %+v", tools.Functions)
			}
			if tools.ToolConfig.Mode != "required" || len(tools.ToolConfig.AllowedFunctionNames) != 0 {
				t.Fatalf("expected both tools to be selectable, got %+v", tools.ToolConfig)
			}
		})
	}
	t.Run("caller-owned reply", func(t *testing.T) {
		tools := aistudio.Tools{
			Functions:  []aistudio.FunctionDeclaration{{Name: replyToolName, Description: "Client reply"}},
			ToolConfig: aistudio.ToolConfig{Mode: "none"},
		}
		request := aistudio.GenerateRequest{Model: antiTruncationPrefix + "gemini-4-carbon", Tools: tools}
		if prepareAntiTruncation(&request) || request.InternalReplyTool || !reflect.DeepEqual(request.Tools, tools) {
			t.Fatalf("client-owned reply tool changed: %+v", request.Tools)
		}
	})
}

func TestUpgradeAntiTruncationStreamsWithoutDuplicateText(t *testing.T) {
	decoder := &aistudio.BuildStreamDecoder{}
	input := make(chan aistudio.Event, 8)
	for _, raw := range []string{
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"output_reply","partialArgs":[{"jsonPath":"$.content","stringValue":"hello "}],"willContinue":true}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.content","stringValue":"world"}],"willContinue":false}}]},"finishReason":"STOP"}]}`,
	} {
		events, err := decoder.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			input <- event
		}
	}
	close(input)
	var text strings.Builder
	for event := range antiTruncationEvents(context.Background(), input) {
		if event.Kind == aistudio.EventToolCall || event.Kind == aistudio.EventToolCallDelta {
			t.Fatal("internal reply tool escaped into public output")
		}
		if event.Kind == aistudio.EventText {
			text.WriteString(event.Text)
		}
	}
	if text.String() != "hello world" {
		t.Fatalf("streamed reply changed: %q", text.String())
	}
}
