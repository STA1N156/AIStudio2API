package aistudio

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateGenerateRequestCatalog(t *testing.T) {
	makeCatalog := func(id string, aliases []string, supported bool) modelCatalog {
		model := Model{
			ID: id, CapabilityOptions: map[string][]string{"aliases": aliases},
			Capabilities: map[string]bool{"transcription_word_timestamps": supported},
		}
		return modelCatalog{
			models:  []Model{model},
			entries: map[string]modelEntry{id: {model: model, defaults: GenerationDefaults{MaxOutputTokens: 65536}}},
		}
	}
	request := GenerateRequest{
		Model:  " models/flash ",
		Config: GenerationConfig{TranscriptionConfig: &TranscriptionConfig{WordTimestamps: true}},
	}
	client := NewClient(ClientOptions{})
	client.setModelCatalog("unrelated", makeCatalog("other", nil, false))
	if err := client.validateGenerateRequest(request); err != nil {
		t.Fatalf("no matching entry should defer validation: %v", err)
	}
	client.setModelCatalog("unsupported-a", makeCatalog("flash", nil, false))
	client.setModelCatalog("unsupported-b", makeCatalog("flash", nil, false))
	if err := client.validateGenerateRequest(request); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "word timestamps") {
		t.Fatalf("all matching entries reject: got %v", err)
	}
	client.setModelCatalog("supported", makeCatalog("flash-preview", []string{"flash"}, true))
	if err := client.validateGenerateRequest(request); err != nil {
		t.Fatalf("a matching entry through an alias accepts: %v", err)
	}
}
