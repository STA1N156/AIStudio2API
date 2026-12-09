package app

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/config"
)

func TestModelQuotaWeightsSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	cfg := config.Default()
	cfg.ModelTiers = map[string][]string{"flash": {"Pro", "Free"}}
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	manager := &runtimeManager{configPath: path}
	weights := config.ModelQuotaWeights{Pro: 2, Ultra: 4.5}
	if _, err := manager.UpdateModelQuotaWeights("抗截断/flash", weights); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UpdateModelQuotaWeights("argon", config.ModelQuotaWeights{Pro: 1, Ultra: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UpdateModelQuotaWeights("flash", config.ModelQuotaWeights{Ultra: 2}); err == nil {
		t.Fatal("zero coefficient accepted")
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ModelQuotaWeights["flash"] != weights || len(saved.ModelQuotaWeights) != 2 {
		t.Fatalf("unexpected saved weights: %v", saved.ModelQuotaWeights)
	}
	if !reflect.DeepEqual(saved.ModelTiers, cfg.ModelTiers) {
		t.Fatalf("tier eligibility changed: %v", saved.ModelTiers)
	}
	remaining, err := manager.UpdateModelQuotaWeights("flash", config.ModelQuotaWeights{Pro: 1, Ultra: 1})
	if err != nil || len(remaining) != 1 || remaining["argon"].Ultra != 3 {
		t.Fatalf("reset changed another model: %v, %v", remaining, err)
	}
}
