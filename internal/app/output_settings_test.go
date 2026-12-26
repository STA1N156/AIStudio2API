package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/config"
)

type outputLimitValidationService struct {
	aistudio.Service
	request aistudio.GenerateRequest
	err     error
}

func (s *outputLimitValidationService) ValidateGenerateRequest(request aistudio.GenerateRequest) error {
	s.request = request
	return s.err
}

func TestFixedModelOutputLimit(t *testing.T) {
	models := []aistudio.Model{
		{ID: "gemini-4-argon", OutputTokenLimit: 32768, InputTokenLimit: 1048576, Capabilities: map[string]bool{"chat_model": true, "output_continuation": true}},
		{ID: "gemini-4-carbon", OutputTokenLimit: 32768, InputTokenLimit: 1048576, Capabilities: map[string]bool{"chat_model": true, "output_continuation": true}},
		{ID: "gemini-4-hydrogen", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-4-neon", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-3.8-flash", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-future", OutputTokenLimit: 131072, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-4-carbon-build", OutputTokenLimit: 32768, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-4-neon-build", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-small", OutputTokenLimit: 32768, InputTokenLimit: 32768, Capabilities: map[string]bool{"chat_model": true, "output_continuation": true}},
		{ID: "gemini-image", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true, "image_route": true}},
		{ID: "gemini-speech", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true, "speech_route": true}},
		{ID: "gemini-transcribe", OutputTokenLimit: 262144, Capabilities: map[string]bool{"chat_model": true, "transcription_output": true}},
		{ID: "gemini-small-interaction", OutputTokenLimit: 32768, InputTokenLimit: 1048576, Capabilities: map[string]bool{"chat_model": true, "output_continuation": true, "interaction_stream": true}},
		{ID: "other-model", OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}},
	}
	textModels := []string{
		"gemini-3.5-flash-lite", "gemini-3.1-pro-preview", "gemini-3.6-flash", "gemini-3.1-flash-lite",
		"gemini-3-flash-preview", "gemini-pro-latest", "gemini-flash-latest", "gemini-flash-lite-latest",
		"gemini-robotics-er-2-preview", "gemini-omni-1.2-flash",
	}
	for _, id := range textModels {
		models = append(models, aistudio.Model{ID: id, OutputTokenLimit: 65536, Capabilities: map[string]bool{"chat_model": true}})
	}
	type testCase struct {
		model          string
		requested      *int64
		want           *int64
		thinkingEffort string
	}
	tests := []testCase{
		{"gemini-4-argon", nil, new(int64(65536)), ""},
		{"gemini-4-argon-low", new(int64(1)), new(int64(65536)), "low"},
		{"gemini-4-carbon", new(int64(131072)), new(int64(65536)), ""},
		{"gemini-4-carbon-high", new(int64(0)), new(int64(65536)), "high"},
		{antiTruncationPrefix + "gemini-4-carbon-low", new(int64(-1)), new(int64(65536)), "low"},
		{"custom-argon-high", new(int64(2048)), new(int64(65536)), "high"},
		{"gemini-4-hydrogen", new(int64(2048)), new(int64(65536)), ""},
		{"gemini-4-neon", nil, new(int64(65536)), ""},
		{"gemini-3.8-flash-low", new(int64(8192)), new(int64(65536)), "low"},
		{"gemini-future", new(int64(131072)), new(int64(65536)), ""},
		{"gemini-4-carbon-build", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-4-neon-build-low", new(int64(1024)), new(int64(1024)), "low"},
		{"gemini-small", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-image", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-speech", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-transcribe", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-small-interaction", new(int64(1024)), new(int64(1024)), ""},
		{"other-model", new(int64(1024)), new(int64(1024)), ""},
		{"gemini-unknown", nil, nil, ""},
	}
	for _, id := range textModels {
		tests = append(tests, testCase{id, new(int64(1)), new(int64(65536)), ""})
	}
	for _, test := range tests {
		t.Run(test.model, func(t *testing.T) {
			stop := errors.New("validation captured")
			upstream := &outputLimitValidationService{err: stop}
			service := &trackedService{
				service: upstream, pool: aistudio.NewAccountPool(nil, 1),
				models:   models,
				requests: newRequestRegistry(t.Context()), dataContext: t.Context(), timeout: time.Minute,
				modelMapping: []config.ModelAlias{{Alias: "custom-argon", Model: "gemini-4-argon"}},
			}
			service.state.Store(serviceRunning)
			request := aistudio.GenerateRequest{ID: "output-limit", Model: test.model,
				Config:   aistudio.GenerationConfig{MaxOutputTokens: test.requested},
				Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: []aistudio.Part{{Text: "hello"}}}},
			}
			prepareAntiTruncation(&request)
			if _, err := service.Generate(t.Context(), request); !errors.Is(err, stop) {
				t.Fatalf("generation did not reach validation: %v", err)
			}
			got := upstream.request.Config
			if test.want == nil {
				if got.MaxOutputTokens != nil {
					t.Fatalf("unexpected output limit: %d", *got.MaxOutputTokens)
				}
			} else if got.MaxOutputTokens == nil || *got.MaxOutputTokens != *test.want {
				t.Fatalf("output limit = %v, want %d", got.MaxOutputTokens, *test.want)
			}
			if got.ReasoningEffort != test.thinkingEffort {
				t.Fatalf("thinking effort = %q, want %q", got.ReasoningEffort, test.thinkingEffort)
			}
		})
	}
}

type emptySettingsService struct {
	managedService
	calls int
}

func (*emptySettingsService) Models(context.Context) ([]aistudio.Model, error) { return nil, nil }
func (*emptySettingsService) CountTokens(context.Context, aistudio.TokenCountRequest) (aistudio.TokenCount, error) {
	return aistudio.TokenCount{}, nil
}
func (*emptySettingsService) State() string                          { return "RUNNING" }
func (*emptySettingsService) ApplyCapacity(int, int, int, int, *int) {}
func (s *emptySettingsService) Generate(context.Context, aistudio.GenerateRequest) (<-chan aistudio.Event, error) {
	s.calls++
	events := make(chan aistudio.Event, 1)
	events <- aistudio.Event{Kind: aistudio.EventFinish, FinishReason: "stop"}
	close(events)
	return events, nil
}

func TestEmptyOutputSettingControlsRetry(t *testing.T) {
	for _, model := range []string{"test", "抗截断/test"} {
		for _, allow := range []bool{false, true} {
			service := &emptySettingsService{}
			manager := &runtimeManager{current: &runtimeGeneration{service: service}}
			manager.allowEmptyOutput.Store(allow)
			events, err := manager.Generate(context.Background(), aistudio.GenerateRequest{
				Model: model, Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: []aistudio.Part{{Text: "hello"}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			for range events {
			}
			want := 2
			if allow || strings.HasPrefix(model, "抗截断/") {
				want = 1
			}
			if service.calls != want {
				t.Fatalf("%s allow=%t: got %d calls, want %d", model, allow, service.calls, want)
			}
		}
	}
}

func TestLogOutputsAreIndependent(t *testing.T) {
	output := &logOutput{dir: t.TempDir()}
	logger := slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: &output.level}))
	if err := output.set(false, false, 20); err != nil {
		t.Fatal(err)
	}
	if logger.Enabled(context.Background(), slog.LevelError) {
		t.Fatal("disabled sinks still format logs")
	}
	if err := output.set(false, true, 20); err != nil {
		t.Fatal(err)
	}
	logger.Info("file-only test")
	if output.console {
		t.Fatal("file logging enabled console logging")
	}
	if err := output.set(false, false, 20); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(output.dir, logFileName))
	if err != nil || !strings.Contains(string(data), "file-only test") {
		t.Fatalf("file logging failed: %v", err)
	}
	if err := output.set(true, false, 20); err != nil {
		t.Fatal(err)
	}
	if !output.console || !logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("console toggle did not apply")
	}
}
