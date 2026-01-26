package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bt-system/internal/ai"
	"bt-system/internal/model"
	"bt-system/internal/repository"
)

type SearchUsecase struct {
	Repo *repository.Repository
}

type SearchItem struct {
	Torrent    model.Torrent
	Similarity *float32
}

func (u *SearchUsecase) Search(ctx context.Context, query string, mode string, page, pageSize int) ([]SearchItem, error) {
	if u.Repo == nil {
		return nil, errors.New("search repository not configured")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return []SearchItem{}, nil
	}
	settings, err := LoadSettings(ctx, u.Repo)
	if err != nil {
		return nil, err
	}
	if len(settings.SearchEnabledMethods) == 0 {
		return nil, errors.New("search disabled")
	}
	if mode == "" {
		mode = settings.SearchDefaultMode
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "fts"
	}
	if mode == "fts_only" {
		mode = "fts"
	}
	if mode == "llm" {
		mode = "ai"
	}
	if mode == "ai" && !settings.MethodEnabled("ai") {
		if settings.MethodEnabled("vector") {
			mode = "vector"
		} else {
			mode = "fts"
		}
	}
	if mode != "fts" && mode != "vector" && mode != "hybrid" && mode != "ai" {
		return nil, fmt.Errorf("unsupported search mode: %s", mode)
	}
	if mode == "hybrid" {
		if !(settings.MethodEnabled("fts") && settings.MethodEnabled("vector")) {
			if settings.MethodEnabled("vector") {
				mode = "vector"
			} else {
				mode = "fts"
			}
		}
	} else if mode == "vector" && !settings.MethodEnabled("vector") {
		mode = "fts"
	} else if mode == "fts" && !settings.MethodEnabled("fts") {
		return nil, errors.New("fts search disabled")
	}
	if mode == "ai" && !settings.AIEnabled {
		if settings.MethodEnabled("fts") {
			mode = "fts"
		} else if settings.MethodEnabled("vector") {
			mode = "vector"
		} else {
			return nil, errors.New("ai search disabled")
		}
	}
	if (mode == "vector" || mode == "hybrid") && (!settings.AIEnabled || !settings.MethodEnabled("vector")) {
		if settings.MethodEnabled("fts") {
			mode = "fts"
		} else {
			return nil, errors.New("vector search disabled")
		}
	}

	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	switch mode {
	case "fts":
		return u.searchFTS(ctx, query, page, pageSize)
	case "vector":
		items, _, err := u.searchVector(ctx, query, settings, page, pageSize)
		return items, err
	case "hybrid":
		return u.searchHybrid(ctx, query, settings, page, pageSize)
	case "ai":
		return u.searchAI(ctx, query, settings, page, pageSize)
	default:
		return nil, fmt.Errorf("unsupported search mode: %s", mode)
	}
}

const aiSearchSystemPrompt = "You rewrite search queries for a torrent metadata index. Return a short keyword query only. No punctuation, no explanations."

func (u *SearchUsecase) searchFTS(ctx context.Context, query string, page, pageSize int) ([]SearchItem, error) {
	results, err := u.Repo.SearchTorrentsFTS(ctx, repository.SearchParams{Query: query, Page: page, PageSize: pageSize})
	if err != nil {
		return nil, err
	}
	items := make([]SearchItem, 0, len(results))
	for _, t := range results {
		items = append(items, SearchItem{Torrent: t})
	}
	return items, nil
}

func (u *SearchUsecase) searchVector(ctx context.Context, query string, settings Settings, page, pageSize int) ([]SearchItem, map[string]struct{}, error) {
	if settings.AIAPIKey == "" {
		return nil, nil, errors.New("ai.api_key not configured")
	}
	if settings.AIProvider != "openai" {
		return nil, nil, fmt.Errorf("unsupported ai.provider: %s", settings.AIProvider)
	}
	client := ai.NewOpenAIClient(settings.AIAPIKey, settings.AIBaseURL, settings.AIModel)
	embedding, err := client.Embed(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	vectorResults, err := u.Repo.SearchTorrentsVector(ctx, repository.SearchParams{Query: query, Page: page, PageSize: pageSize}, embedding, 0.7)
	if err != nil {
		return nil, nil, err
	}
	items := make([]SearchItem, 0, len(vectorResults))
	seen := make(map[string]struct{}, len(vectorResults))
	for _, row := range vectorResults {
		id := row.ID.String()
		seen[id] = struct{}{}
		sim := row.Similarity
		items = append(items, SearchItem{Torrent: row.Torrent, Similarity: &sim})
	}
	return items, seen, nil
}

func (u *SearchUsecase) searchHybrid(ctx context.Context, query string, settings Settings, page, pageSize int) ([]SearchItem, error) {
	items, seen, err := u.searchVector(ctx, query, settings, page, pageSize)
	if err != nil {
		return nil, err
	}
	if !settings.MethodEnabled("fts") || len(items) >= pageSize {
		return items, nil
	}
	ftsResults, err := u.Repo.SearchTorrentsFTS(ctx, repository.SearchParams{Query: query, Page: 1, PageSize: pageSize})
	if err != nil {
		return items, nil
	}
	for _, t := range ftsResults {
		if len(items) >= pageSize {
			break
		}
		if _, ok := seen[t.ID.String()]; ok {
			continue
		}
		items = append(items, SearchItem{Torrent: t})
	}
	return items, nil
}

func (u *SearchUsecase) searchAI(ctx context.Context, query string, settings Settings, page, pageSize int) ([]SearchItem, error) {
	refined, err := u.buildAISearchQuery(ctx, query, settings)
	if err != nil {
		return nil, err
	}
	if refined == "" {
		refined = query
	}
	if settings.MethodEnabled("vector") && settings.AIEnabled {
		if settings.MethodEnabled("fts") {
			return u.searchHybrid(ctx, refined, settings, page, pageSize)
		}
		items, _, err := u.searchVector(ctx, refined, settings, page, pageSize)
		return items, err
	}
	return u.searchFTS(ctx, refined, page, pageSize)
}

func (u *SearchUsecase) buildAISearchQuery(ctx context.Context, query string, settings Settings) (string, error) {
	if settings.AISearchAPIKey == "" {
		return "", errors.New("ai.search_api_key not configured")
	}
	if settings.AISearchProvider != "openai" {
		return "", fmt.Errorf("unsupported ai.search_provider: %s", settings.AISearchProvider)
	}
	if strings.TrimSpace(settings.AISearchModel) == "" {
		return "", errors.New("ai.search_model not configured")
	}
	client := ai.NewChatClient(settings.AISearchAPIKey, settings.AISearchBaseURL, settings.AISearchModel)
	response, err := client.Complete(ctx, aiSearchSystemPrompt, query)
	if err != nil {
		return "", err
	}
	return normalizeAIQuery(response), nil
}

func normalizeAIQuery(query string) string {
	query = strings.TrimSpace(query)
	query = strings.Trim(query, "`\"")
	if idx := strings.IndexAny(query, "\n\r"); idx >= 0 {
		query = strings.TrimSpace(query[:idx])
	}
	if strings.HasPrefix(strings.ToLower(query), "query:") {
		query = strings.TrimSpace(query[6:])
	}
	if len(query) > 200 {
		query = strings.TrimSpace(query[:200])
	}
	return query
}
