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
	if mode == "ai" {
		mode = "vector"
	}
	if mode == "fts_only" {
		mode = "fts"
	}
	if mode != "fts" && mode != "vector" && mode != "hybrid" {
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
		results, err := u.Repo.SearchTorrentsFTS(ctx, repository.SearchParams{Query: query, Page: page, PageSize: pageSize})
		if err != nil {
			return nil, err
		}
		items := make([]SearchItem, 0, len(results))
		for _, t := range results {
			items = append(items, SearchItem{Torrent: t})
		}
		return items, nil
	case "vector", "hybrid":
		if settings.AIAPIKey == "" {
			return nil, errors.New("ai.api_key not configured")
		}
		if settings.AIProvider != "openai" {
			return nil, fmt.Errorf("unsupported ai.provider: %s", settings.AIProvider)
		}
		client := ai.NewOpenAIClient(settings.AIAPIKey, settings.AIBaseURL, settings.AIModel)
		embedding, err := client.Embed(ctx, query)
		if err != nil {
			return nil, err
		}
		vectorResults, err := u.Repo.SearchTorrentsVector(ctx, repository.SearchParams{Query: query, Page: page, PageSize: pageSize}, embedding, 0.7)
		if err != nil {
			return nil, err
		}
		items := make([]SearchItem, 0, len(vectorResults))
		seen := make(map[string]struct{}, len(vectorResults))
		for _, row := range vectorResults {
			id := row.ID.String()
			seen[id] = struct{}{}
			sim := row.Similarity
			items = append(items, SearchItem{Torrent: row.Torrent, Similarity: &sim})
		}
		if mode == "hybrid" && len(items) < pageSize {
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
		}
		return items, nil
	default:
		return nil, fmt.Errorf("unsupported search mode: %s", mode)
	}
}
