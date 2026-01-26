package usecase

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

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
	chunks := buildChunks(*torrentRow)
	if len(chunks) == 0 {
		return errors.New("empty chunks")
	}
	rows := make([]model.TorrentEmbedding, 0, len(chunks))
	for i, chunk := range chunks {
		embedding, err := u.AI.Embed(ctx, chunk)
		if err != nil {
			return err
		}
		hash := sha1.Sum([]byte(chunk))
		rows = append(rows, model.TorrentEmbedding{
			TorrentID:  torrentID,
			ChunkIndex: i,
			ChunkHash:  hex.EncodeToString(hash[:]),
			ChunkText:  chunk,
			Embedding:  embedding,
			CreatedAt:  time.Now(),
			UpdatedAt:  time.Now(),
		})
	}
	return u.Repo.ReplaceTorrentEmbeddings(ctx, torrentID, rows)
}

func buildChunks(t model.Torrent) []string {
	if t.Name == "" {
		return nil
	}
	lines := make([]string, 0, 16)
	lines = append(lines, fmt.Sprintf("Title: %s", cleanText(t.Name)))
	if t.Description != nil && strings.TrimSpace(*t.Description) != "" {
		lines = append(lines, fmt.Sprintf("Description: %s", cleanText(*t.Description)))
	}
	if t.Comment != nil && strings.TrimSpace(*t.Comment) != "" {
		lines = append(lines, fmt.Sprintf("Comment: %s", cleanText(*t.Comment)))
	}
	files := append([]model.FileMeta(nil), t.Files...)
	if len(files) > 0 {
		sort.Slice(files, func(i, j int) bool {
			if files[i].Size == files[j].Size {
				return files[i].Path < files[j].Path
			}
			return files[i].Size > files[j].Size
		})
	}
	for _, f := range files {
		if strings.TrimSpace(f.Path) == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s (%d)", cleanText(f.Path), f.Size))
	}
	return chunkLines(lines, 4000)
}

func chunkLines(lines []string, limit int) []string {
	if limit <= 0 {
		return nil
	}
	chunks := make([]string, 0, 8)
	var builder strings.Builder
	flush := func() {
		text := strings.TrimSpace(builder.String())
		if text == "" {
			builder.Reset()
			return
		}
		chunks = append(chunks, text)
		builder.Reset()
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if builder.Len() == 0 {
			if len(line) > limit {
				chunks = append(chunks, splitText(line, limit)...)
				continue
			}
			builder.WriteString(line)
			continue
		}
		if builder.Len()+1+len(line) > limit {
			flush()
			if len(line) > limit {
				chunks = append(chunks, splitText(line, limit)...)
				continue
			}
			builder.WriteString(line)
			continue
		}
		builder.WriteString(" ")
		builder.WriteString(line)
	}
	flush()
	return chunks
}

func splitText(text string, limit int) []string {
	if limit <= 0 || text == "" {
		return nil
	}
	runes := []rune(text)
	chunks := make([]string, 0, (len(runes)/limit)+1)
	for start := 0; start < len(runes); start += limit {
		end := start + limit
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, strings.TrimSpace(string(runes[start:end])))
	}
	return chunks
}

func cleanText(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\t", " ")
	value = strings.Join(strings.Fields(value), " ")
	return value
}
