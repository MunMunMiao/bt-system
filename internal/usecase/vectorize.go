package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"

	"bt-system/internal/ai"
	"bt-system/internal/model"
	"bt-system/internal/repository"
)

type VectorizeUsecase struct {
	Repo *repository.Repository
	AI   *ai.OpenAIClient
}

func (u *VectorizeUsecase) Vectorize(ctx context.Context, torrentID uuid.UUID) error {
	if u.Repo == nil || u.AI == nil {
		return errors.New("vectorize dependencies not configured")
	}
	torrentRow, err := u.Repo.GetTorrent(ctx, torrentID)
	if err != nil {
		return err
	}
	files, err := u.Repo.ListFiles(ctx, torrentID)
	if err != nil {
		return err
	}
	prompt := buildPrompt(*torrentRow, files)
	if prompt == "" {
		return errors.New("empty prompt")
	}
	embedding, err := u.AI.Embed(ctx, prompt)
	if err != nil {
		return err
	}
	return u.Repo.UpdateTorrentEmbedding(ctx, torrentID, embedding)
}

func buildPrompt(t model.Torrent, files []model.TorrentFile) string {
	if t.Name == "" {
		return ""
	}
	cleanTitle := cleanText(t.Name)
	if len(files) == 0 {
		return fmt.Sprintf("Title: %s; Files: ; Tags: ", cleanTitle)
	}
	sorted := make([]model.TorrentFile, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Size == sorted[j].Size {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Size > sorted[j].Size
	})
	limit := 5
	if len(sorted) < limit {
		limit = len(sorted)
	}
	fileNames := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		if sorted[i].Path == "" {
			continue
		}
		fileNames = append(fileNames, cleanText(sorted[i].Path))
	}
	return fmt.Sprintf("Title: %s; Files: %s; Tags: ", cleanTitle, strings.Join(fileNames, ", "))
}

func cleanText(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\t", " ")
	value = strings.Join(strings.Fields(value), " ")
	return value
}
