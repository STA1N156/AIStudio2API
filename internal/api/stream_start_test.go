package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

type delayedStreamService struct {
	event aistudio.Event
	tail  []aistudio.Event
}

func (s delayedStreamService) Models(context.Context) ([]aistudio.Model, error) {
	return nil, nil
}

func (s delayedStreamService) CountTokens(context.Context, aistudio.TokenCountRequest) (aistudio.TokenCount, error) {
	return aistudio.TokenCount{}, nil
}

func (s delayedStreamService) Generate(ctx context.Context, _ aistudio.GenerateRequest) (<-chan aistudio.Event, error) {
	events := make(chan aistudio.Event, 4)
	go func() {
		defer close(events)
		events <- aistudio.Event{Kind: aistudio.EventText}
		events <- aistudio.Event{Kind: aistudio.EventUsage, Usage: &aistudio.Usage{InputTokens: 7, TotalTokens: 7}}
		time.Sleep(12 * time.Second)
		select {
		case events <- s.event:
		case <-ctx.Done():
			return
		}
		for _, event := range s.tail {
			events <- event
		}
		events <- aistudio.Event{Kind: aistudio.EventFinish, FinishReason: "stop"}
	}()
	return events, nil
}

type timedStreamRecorder struct {
	*httptest.ResponseRecorder
	firstHeader time.Time
}

func (w *timedStreamRecorder) WriteHeader(status int) {
	if w.firstHeader.IsZero() {
		w.firstHeader = time.Now()
	}
	w.ResponseRecorder.WriteHeader(status)
}

func TestStreamStartDelayedErrorKeepsHTTPStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{event: aistudio.Event{
			Kind: aistudio.EventError, Err: &aistudio.RPCError{StatusCode: 403, Message: "permission denied"},
		}}}
		w := &timedStreamRecorder{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		started := time.Now()
		s.handleChatCompletions(w, r)
		if w.Code != http.StatusForbidden || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("expected plain HTTP 403, got %d %s: %s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		if w.firstHeader.Sub(started) != 12*time.Second {
			t.Fatalf("response started early: %s", w.firstHeader.Sub(started))
		}
	})
}

func TestStreamStartFirstChunkContainsOutput(t *testing.T) {
	for _, item := range []struct {
		kind  aistudio.EventKind
		field string
	}{{aistudio.EventText, "content"}, {aistudio.EventReasoning, "reasoning_content"}} {
		t.Run(item.field, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{
					event: aistudio.Event{Kind: item.kind, Text: "hello"},
					tail:  []aistudio.Event{{Kind: aistudio.EventText, Text: "reply"}},
				}}
				w := &timedStreamRecorder{ResponseRecorder: httptest.NewRecorder()}
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`))
				started := time.Now()
				s.handleChatCompletions(w, r)
				if w.firstHeader.Sub(started) != 12*time.Second {
					t.Fatalf("response started early: %s", w.firstHeader.Sub(started))
				}
				line, _, _ := strings.Cut(w.Body.String(), "\n")
				var chunk struct {
					Choices []struct{ Delta map[string]any }
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
					t.Fatal(err)
				}
				if len(chunk.Choices) != 1 || chunk.Choices[0].Delta[item.field] != "hello" || chunk.Choices[0].Delta["role"] != "assistant" {
					t.Fatalf("first chunk is not actual output: %s", line)
				}
				if !strings.Contains(w.Body.String(), `"prompt_tokens":7`) {
					t.Fatal("prefetched usage was lost")
				}
			})
		})
	}
}

func TestStreamUsageDefault(t *testing.T) {
	for _, test := range []struct {
		name, options string
		wantUsage     bool
	}{
		{"omitted", "", true},
		{"empty", `,"stream_options":{}`, true},
		{"null", `,"stream_options":null`, true},
		{"enabled", `,"stream_options":{"include_usage":true}`, true},
		{"disabled", `,"stream_options":{"include_usage":false}`, false},
	} {
		for _, event := range []aistudio.Event{
			{Kind: aistudio.EventText, Text: "reply"},
			{Kind: aistudio.EventToolCall, Part: aistudio.Part{FunctionCall: &aistudio.FunctionCall{Name: "lookup", Arguments: json.RawMessage(`{"query":"hello"}`)}}},
		} {
			t.Run(test.name+"/"+string(event.Kind), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{
						event: event,
						tail: []aistudio.Event{{Kind: aistudio.EventUsage, Usage: &aistudio.Usage{
							InputTokens: 100, ToolTokens: 20, OutputTokens: 5, ReasoningTokens: 3, TotalTokens: 128,
						}}},
					}}
					w := httptest.NewRecorder()
					body := `{"model":"test","stream":true,"messages":[{"role":"user","content":"hello"}]` + test.options + `}`
					s.handleChatCompletions(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
					if w.Code != http.StatusOK || !strings.HasSuffix(w.Body.String(), "data: [DONE]\n\n") {
						t.Fatalf("stream did not finish normally: HTTP %d %s", w.Code, w.Body.String())
					}
					usageChunks := 0
					for _, line := range strings.Split(w.Body.String(), "\n") {
						data, ok := strings.CutPrefix(line, "data: ")
						if !ok || data == "[DONE]" {
							continue
						}
						var chunk struct {
							Choices []json.RawMessage
							Usage   *struct {
								PromptTokens     int64 `json:"prompt_tokens"`
								CompletionTokens int64 `json:"completion_tokens"`
								TotalTokens      int64 `json:"total_tokens"`
							}
						}
						if err := json.Unmarshal([]byte(data), &chunk); err != nil {
							t.Fatal(err)
						}
						if chunk.Usage == nil {
							continue
						}
						usageChunks++
						if len(chunk.Choices) != 0 || chunk.Usage.PromptTokens != 120 || chunk.Usage.CompletionTokens != 8 || chunk.Usage.TotalTokens != 128 {
							t.Fatalf("incorrect final usage: %s", data)
						}
					}
					if (usageChunks == 1) != test.wantUsage || usageChunks > 1 {
						t.Fatalf("got %d usage chunks, want usage=%t", usageChunks, test.wantUsage)
					}
				})
			})
		}
	}
}

func TestStreamErrorKeepsFinalUsage(t *testing.T) {
	for _, test := range []struct {
		name, options string
		wantUsage     bool
	}{
		{"default", "", true},
		{"disabled", `,"stream_options":{"include_usage":false}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{
					event: aistudio.Event{Kind: aistudio.EventText, Text: "visible reply"},
					tail: []aistudio.Event{
						{Kind: aistudio.EventUsage, Usage: &aistudio.Usage{InputTokens: 100, CachedTokens: 40, OutputTokens: 5, ReasoningTokens: 3, TotalTokens: 108}},
						{Kind: aistudio.EventError, Err: errors.New("stream interrupted")},
					},
				}}
				w := httptest.NewRecorder()
				body := `{"model":"test","stream":true,"messages":[{"role":"user","content":"hello"}]` + test.options + `}`
				s.handleChatCompletions(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
				data := w.Body.String()
				if !strings.Contains(data, "visible reply") || !strings.Contains(data, "stream interrupted") || !strings.HasSuffix(data, "data: [DONE]\n\n") {
					t.Fatalf("body or error lost: %s", data)
				}
				if strings.Contains(data, `"finish_reason":"stop"`) {
					t.Fatal("real error reported as a successful finish")
				}
				usageAt := strings.Index(data, `"usage":{`)
				if (usageAt >= 0) != test.wantUsage {
					t.Fatalf("unexpected usage frame: %s", data)
				}
				if test.wantUsage && (usageAt > strings.Index(data, "stream interrupted") || !strings.Contains(data, `"cached_tokens":40`) || !strings.Contains(data, `"reasoning_tokens":3`) || !strings.Contains(data, `"total_tokens":108`)) {
					t.Fatalf("final usage missing or after error: %s", data)
				}
			})
		})
	}
}

func TestEmptyOutputReturns400(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{
					event: aistudio.Event{Kind: aistudio.EventText, Text: " \n\t"},
				}}
				w := httptest.NewRecorder()
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(fmt.Sprintf(
					`{"model":"test","stream":%t,"messages":[{"role":"user","content":"hello"}]}`, stream)))
				s.handleChatCompletions(w, r)
				if w.Code != 400 || !strings.Contains(w.Body.String(), `"message":"`+emptyOutputMessage+`"`) || !strings.Contains(w.Body.String(), `"status":"EMPTY_MODEL_OUTPUT"`) {
					t.Fatalf("expected empty-output HTTP 400, got %d: %s", w.Code, w.Body.String())
				}
			})
		})
	}
}

func TestEmptyOutputDoesNotRejectToolsOrMedia(t *testing.T) {
	for _, event := range []aistudio.Event{
		{Kind: aistudio.EventText, Text: "reply"},
		{Kind: aistudio.EventToolCall, Part: aistudio.Part{FunctionCall: &aistudio.FunctionCall{Name: "tool", Arguments: json.RawMessage(`{}`)}}},
		{Kind: aistudio.EventMedia, Part: aistudio.Part{InlineData: &aistudio.Blob{MIME: "image/png", Data: []byte{1}}}},
		{Kind: aistudio.EventExecutableCode, ExecutableCode: &aistudio.ExecutableCode{Code: "print(1)"}},
	} {
		var result generationResult
		if err := result.apply(event); err != nil {
			t.Fatal(err)
		}
		if err := result.apply(aistudio.Event{Kind: aistudio.EventFinish}); err != nil {
			t.Fatalf("valid %s was rejected: %v", event.Kind, err)
		}
	}
	var result generationResult
	_ = result.apply(aistudio.Event{Kind: aistudio.EventReasoning, Text: "thinking only"})
	err := result.apply(aistudio.Event{Kind: aistudio.EventFinish})
	if err == nil || statusFromError(err) != 400 || err.Error() != emptyOutputMessage {
		t.Fatalf("reasoning-only output should fail with 400: %v", err)
	}
}

func TestEmptyOutputSetting(t *testing.T) {
	for _, protocol := range []string{"openai", "gemini", "anthropic", "responses"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var allow atomic.Bool
					handler := NewHandler(delayedStreamService{event: aistudio.Event{Kind: aistudio.EventText}}, Config{AllowEmptyOutput: allow.Load})
					path := "/v1/chat/completions"
					body := fmt.Sprintf(`{"model":"test","stream":%t,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`, stream)
					switch protocol {
					case "gemini":
						path = "/v1beta/models/test:generateContent"
						if stream {
							path = "/v1beta/models/test:streamGenerateContent?alt=sse"
						}
						body = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
					case "anthropic":
						path = "/v1/messages"
						body = fmt.Sprintf(`{"model":"test","stream":%t,"max_tokens":128,"messages":[{"role":"user","content":"hello"}]}`, stream)
					case "responses":
						path = "/v1/responses"
						body = fmt.Sprintf(`{"model":"test","stream":%t,"input":"hello"}`, stream)
					}
					for _, enabled := range []bool{false, true, false} {
						allow.Store(enabled)
						w := httptest.NewRecorder()
						handler.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
						want := http.StatusBadRequest
						if enabled {
							want = http.StatusOK
						}
						if w.Code != want {
							t.Fatalf("allow=%t: got %d: %s", enabled, w.Code, w.Body.String())
						}
						if enabled && strings.Contains(w.Body.String(), "EMPTY_MODEL_OUTPUT") {
							t.Fatal("empty result was converted to an error")
						}
					}
				})
			})
		}
	}
}

func TestUpstreamErrorsKeepStatusAndMessage(t *testing.T) {
	writers := []struct {
		name  string
		write func(http.ResponseWriter, error)
	}{
		{"OpenAI", writeOpenAIRequestError},
		{"Anthropic", writeAnthropicRequestError},
		{"Gemini", writeGeminiRequestError},
	}
	for _, status := range []int{400, 401, 403, 404, 429, 500, 503, 529} {
		for _, writer := range writers {
			t.Run(fmt.Sprintf("%s/%d", writer.name, status), func(t *testing.T) {
				err := errors.Join(&aistudio.RPCError{StatusCode: status, Message: "original upstream message"}, context.DeadlineExceeded)
				w := httptest.NewRecorder()
				writer.write(w, err)
				var payload struct {
					Error struct {
						Code    int
						Message string
						Status  string
					}
				}
				if decodeErr := json.Unmarshal(w.Body.Bytes(), &payload); decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if w.Code != status || payload.Error.Code != status || payload.Error.Message != "original upstream message" || payload.Error.Status == "" {
					t.Fatalf("upstream error was changed: HTTP %d %s", w.Code, w.Body.String())
				}
			})
		}
	}
	for _, writer := range writers {
		w := httptest.NewRecorder()
		writer.write(w, emptyOutputError{})
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"status":"EMPTY_MODEL_OUTPUT"`) || !strings.Contains(w.Body.String(), (emptyOutputError{}).Error()) {
			t.Fatalf("%s empty error not aligned: %s", writer.name, w.Body.String())
		}
	}
}

func TestJSONUpstreamErrorIsPreserved(t *testing.T) {
	raw := []byte(`{"error":{"code":404,"message":"missing model","status":"NOT_FOUND","details":[{"reason":"MODEL_NOT_FOUND"}]},"requestId":"test-id"}`)
	err := aistudio.DecodeRPCError("GenerateContent", 404, raw)
	w := httptest.NewRecorder()
	writeOpenAIRequestError(w, err)
	var expected, actual any
	_ = json.Unmarshal(raw, &expected)
	_ = json.Unmarshal(w.Body.Bytes(), &actual)
	expectedJSON, _ := json.Marshal(expected)
	actualJSON, _ := json.Marshal(actual)
	if w.Code != 404 || string(expectedJSON) != string(actualJSON) || err.Message != "missing model" {
		t.Fatalf("upstream JSON was changed: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestInputTokenLimitErrorMessage(t *testing.T) {
	const message = "The input token count exceeds the maximum number of tokens allowed 131072."
	const notice = "预设或其他内容被谷歌拦截，并试图路由至降智模型，已帮您拦截降智路由，请自行排查预设或其他内容"
	for _, test := range []struct {
		name, message, want string
		status              int
		jsonBody            bool
	}{
		{"exact", message, notice, 400, false},
		{"wrapped", "[original: beyond::dependency::INVALID_ARGUMENT] " + message + " (qos=CRITICAL)", notice, 400, false},
		{"json", message, notice, 400, true},
		{"other 400", "invalid argument", "invalid argument", 400, false},
		{"other limit", "The input token count exceeds the maximum number of tokens allowed 65536.", "The input token count exceeds the maximum number of tokens allowed 65536.", 400, false},
		{"other status", message, message, 429, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := &aistudio.RPCError{StatusCode: test.status, Code: 3, Message: test.message}
			if test.jsonBody {
				raw, _ := json.Marshal(map[string]any{"error": map[string]any{"code": test.status, "message": test.message, "status": "INVALID_ARGUMENT"}, "requestId": "test-id"})
				err = aistudio.DecodeRPCError("GenerateContent", test.status, raw)
			}
			w := httptest.NewRecorder()
			writeOpenAIRequestError(w, err)
			var payload struct {
				Error struct {
					Code    int
					Message string
				}
				RequestID string `json:"requestId"`
			}
			if decodeErr := json.Unmarshal(w.Body.Bytes(), &payload); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if w.Code != test.status || payload.Error.Code != test.status || payload.Error.Message != test.want {
				t.Fatalf("unexpected error response: HTTP %d %s", w.Code, w.Body.String())
			}
			if err.Message != test.message || test.jsonBody && payload.RequestID != "test-id" {
				t.Fatal("original error or other response fields were changed")
			}
		})
	}
}

func TestStreamErrorKeepsUpstreamCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &server{thoughtSignatures: newThoughtSignatureStore(), service: delayedStreamService{
			event: aistudio.Event{Kind: aistudio.EventText, Text: "partial response"},
			tail:  []aistudio.Event{{Kind: aistudio.EventError, Err: &aistudio.RPCError{StatusCode: 404, Message: "missing model"}}},
		}}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		s.handleChatCompletions(w, r)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `"code":404`) || !strings.Contains(body, `"message":"missing model"`) || !strings.Contains(body, "data: [DONE]") {
			t.Fatalf("stream error was changed or not terminated: HTTP %d %s", w.Code, body)
		}
	})
}
