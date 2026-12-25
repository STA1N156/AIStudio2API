package aistudio

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestUpgradeToolNameRoundTrip(t *testing.T) {
	request := GenerateRequest{
		Model: "test", System: []string{"Keep the original user instructions."}, SystemTail: "custom tail",
		InternalReplyTool: true,
		Tools: Tools{
			Functions:  []FunctionDeclaration{{Name: "1tool"}, {Name: "f_1tool"}, {Name: "get sticker"}, {Name: "output_reply"}},
			ToolConfig: ToolConfig{Mode: "required", StreamReplyArguments: true},
		},
		Contents: []Content{
			{Role: RoleAssistant, Parts: []Part{{FunctionCall: &FunctionCall{ID: "call", Name: "get sticker", Arguments: json.RawMessage(`{}`)}}}},
			{Role: RoleUser, Parts: []Part{{FunctionResult: &FunctionResult{ID: "call", Name: "get sticker", Content: json.RawMessage(`{"ok":true}`)}}}},
		},
	}
	prepared, _, err := prepareToolRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	wire := prepared.withWireFunctionNames()
	names, originals := buildFunctionNameMap(prepared.Tools.Functions, prepared.Contents)
	seen := map[string]bool{}
	for i, function := range wire.Tools.Functions {
		if !validWireFunctionName(function.Name) || seen[function.Name] {
			t.Fatalf("invalid or colliding function: %q", function.Name)
		}
		seen[function.Name] = true
		if wire.Tools.Functions[i].Name != names[request.Tools.Functions[i].Name] {
			t.Fatal("declaration mapping differs")
		}
	}
	if names["output_reply"] != "output_reply" || !wire.InternalReplyTool || !wire.Tools.ToolConfig.StreamReplyArguments || wire.SystemTail != request.SystemTail {
		t.Fatal("custom reply settings changed")
	}
	if request.Tools.Functions[0].Name != "1tool" || request.Contents[0].Parts[0].FunctionCall.Name != "get sticker" {
		t.Fatal("input request was mutated")
	}
	if wire.Contents[0].Parts[0].FunctionCall.Name != names["get sticker"] || wire.Contents[1].Parts[0].FunctionResult.Name != names["get sticker"] {
		t.Fatal("history was not mapped consistently")
	}
	if !strings.HasPrefix(wire.System[0], request.System[0]) || !strings.Contains(wire.System[0], names["get sticker"]) {
		t.Fatal("required-tool instruction was not preserved")
	}
	for _, kind := range []EventKind{EventToolCallDelta, EventToolCall} {
		var got Event
		emit := restoreFunctionNamesMap(originals, func(event Event) error { got = event; return nil })
		args := json.RawMessage(`{"text":"hello"}`)
		if err := emit(Event{Kind: kind, FunctionCall: &FunctionCall{Name: names["get sticker"], Arguments: args}}); err != nil {
			t.Fatal(err)
		}
		if got.Kind != kind || got.FunctionCall.Name != "get sticker" || !bytes.Equal(got.FunctionCall.Arguments, args) {
			t.Fatal("tool event did not round-trip")
		}
	}
}

func TestUpgradeLazyAttachmentRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte("attachment-"), 10000)
	raw := []byte(base64.StdEncoding.EncodeToString(data))
	blob := NewLazyBlob("application/octet-stream", raw)
	if blob.Empty() || blob.Size() != len(data) || blob.lazy.decoded != nil {
		t.Fatal("attachment was eagerly decoded or has the wrong size")
	}
	encoded, offset, err := marshalWAAArray([]any{Base64JSON(blob), nil, "tail"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if blob.lazy.decoded != nil || string(encoded[offset:offset+4]) != "null" || !bytes.Contains(encoded, raw) {
		t.Fatal("wire encoding decoded the attachment or changed proof position")
	}
	read, err := io.ReadAll(blob.NewReader())
	if err != nil || !bytes.Equal(read, data) || blob.SHA256() != sha256.Sum256(data) || !bytes.Equal(blob.Bytes(), data) {
		t.Fatal("attachment data changed")
	}
}

func TestUpgradeContinuationAndVoice(t *testing.T) {
	config := continueGenerationConfig([]any{nil, nil, nil, int64(65536)}, 1, 16384)
	if config[3] != int64(32768) || config[45] != int64(1) {
		t.Fatalf("continuation config = %v", config)
	}
	config = continueGenerationConfig([]any{nil, nil, nil, int64(65536)}, 5, 16384)
	if config[3] != int64(65536) {
		t.Fatal("continuation exceeded the text output limit")
	}
	voice, err := decodeDefaultVoice(json.RawMessage(`["live-voice","tts-voice"]`), "$", nil, nil, false, true)
	if err != nil || voice != "tts-voice" {
		t.Fatalf("voice = %q, err = %v", voice, err)
	}
}
