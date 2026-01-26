package usecase

import (
	"context"
	"os"
	"strconv"
	"strings"

	"bt-system/internal/repository"
)

type Settings struct {
	SearchEnabledMethods map[string]bool
	SearchDefaultMode    string
	AIEnabled            bool
	AIProvider           string
	AIAPIKey             string
	AIBaseURL            string
	AIModel              string
	AIDimension          int
	AISearchProvider     string
	AISearchAPIKey       string
	AISearchBaseURL      string
	AISearchModel        string
}

func LoadSettings(ctx context.Context, repo *repository.Repository) (Settings, error) {
	settings := Settings{
		SearchEnabledMethods: map[string]bool{"fts": true},
		SearchDefaultMode:    "fts",
		AIEnabled:            false,
		AIProvider:           "openai",
		AIBaseURL:            "https://api.openai.com/v1",
		AIModel:              "text-embedding-3-small",
		AIDimension:          1536,
		AISearchProvider:     "openai",
		AISearchBaseURL:      "https://api.openai.com/v1",
	}
	if repo == nil {
		return settings, nil
	}
	keys := []string{
		"search.enabled_methods",
		"search.default_mode",
		"ai.enabled",
		"ai.provider",
		"ai.base_url",
		"ai.api_key",
		"ai.model",
		"ai.embedding_model",
		"ai.dimension",
		"ai.search_provider",
		"ai.search_base_url",
		"ai.search_api_key",
		"ai.search_model",
	}
	rows, err := repo.ListSettings(ctx, keys)
	if err != nil {
		return settings, err
	}
	values := map[string]string{}
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	if raw, ok := values["search.enabled_methods"]; ok {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			settings.SearchEnabledMethods = map[string]bool{}
		} else {
			methods := map[string]bool{}
			for _, part := range strings.Split(raw, ",") {
				part = strings.ToLower(strings.TrimSpace(part))
				if part == "" {
					continue
				}
				methods[part] = true
			}
			settings.SearchEnabledMethods = methods
		}
	}
	if raw := strings.TrimSpace(values["search.default_mode"]); raw != "" {
		settings.SearchDefaultMode = strings.ToLower(raw)
	}
	if raw := strings.TrimSpace(values["ai.enabled"]); raw != "" {
		settings.AIEnabled = raw == "true" || raw == "1" || strings.EqualFold(raw, "yes")
	}
	if raw := strings.TrimSpace(values["ai.provider"]); raw != "" {
		settings.AIProvider = strings.ToLower(raw)
	}
	if raw := strings.TrimSpace(values["ai.base_url"]); raw != "" {
		settings.AIBaseURL = raw
	}
	if raw := strings.TrimSpace(values["ai.model"]); raw != "" {
		settings.AIModel = raw
	} else if raw := strings.TrimSpace(values["ai.embedding_model"]); raw != "" {
		settings.AIModel = raw
	}
	if raw := strings.TrimSpace(values["ai.dimension"]); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			settings.AIDimension = parsed
		}
	}
	if raw := strings.TrimSpace(values["ai.api_key"]); raw != "" {
		settings.AIAPIKey = raw
	}
	if settings.AIAPIKey == "" {
		settings.AIAPIKey = os.Getenv("OPENAI_API_KEY")
	}
	if raw := strings.TrimSpace(values["ai.search_provider"]); raw != "" {
		settings.AISearchProvider = strings.ToLower(raw)
	} else {
		settings.AISearchProvider = settings.AIProvider
	}
	if raw := strings.TrimSpace(values["ai.search_base_url"]); raw != "" {
		settings.AISearchBaseURL = raw
	} else {
		settings.AISearchBaseURL = settings.AIBaseURL
	}
	if raw := strings.TrimSpace(values["ai.search_model"]); raw != "" {
		settings.AISearchModel = raw
	}
	if raw := strings.TrimSpace(values["ai.search_api_key"]); raw != "" {
		settings.AISearchAPIKey = raw
	}
	if settings.AISearchAPIKey == "" {
		settings.AISearchAPIKey = settings.AIAPIKey
	}
	return settings, nil
}

func (s Settings) MethodEnabled(name string) bool {
	return s.SearchEnabledMethods[strings.ToLower(name)]
}
