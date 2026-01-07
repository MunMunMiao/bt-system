package usecase

import (
	"context"
	"testing"
)

func TestLoadSettings_Defaults(t *testing.T) {
	settings, err := LoadSettings(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !settings.MethodEnabled("fts") {
		t.Fatal("expected fts enabled by default")
	}
	if settings.SearchDefaultMode != "fts" {
		t.Fatalf("expected default mode fts, got %s", settings.SearchDefaultMode)
	}
	if settings.AIEnabled {
		t.Fatal("expected AI disabled by default")
	}
	if settings.AIProvider != "openai" {
		t.Fatalf("expected provider openai, got %s", settings.AIProvider)
	}
	if settings.AIBaseURL == "" || settings.AIModel == "" {
		t.Fatal("expected ai base url and model defaults")
	}
	if settings.AIDimension <= 0 {
		t.Fatalf("expected positive dimension, got %d", settings.AIDimension)
	}
}

func TestSettings_MethodEnabled(t *testing.T) {
	settings := Settings{SearchEnabledMethods: map[string]bool{"fts": true}}
	if !settings.MethodEnabled("FTS") {
		t.Fatal("expected method enabled to be case-insensitive")
	}
	if settings.MethodEnabled("vector") {
		t.Fatal("expected vector disabled")
	}
}
