package usecase

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"bt-system/internal/model"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/torrent"
)

func ApplyTorrentMetadata(ctx context.Context, repo *repository.Repository, q *queue.Queue, torrentID uuid.UUID, rawFile []byte) error {
	if repo == nil {
		return errors.New("metadata repository not configured")
	}
	if torrentID == uuid.Nil {
		return errors.New("missing torrent id")
	}
	if len(rawFile) == 0 {
		return errors.New("missing raw_file")
	}
	parsed, err := torrent.Parse(rawFile)
	if err != nil {
		return err
	}
	files := make([]model.TorrentFile, 0, len(parsed.Files))
	filesMeta := make([]model.FileMeta, 0, len(parsed.Files))
	for i, f := range parsed.Files {
		files = append(files, model.TorrentFile{
			TorrentID: torrentID,
			Idx:       i,
			Path:      f.Path,
			Size:      f.Size,
		})
		if strings.TrimSpace(f.Path) != "" {
			filesMeta = append(filesMeta, model.FileMeta{Path: f.Path, Size: f.Size})
		}
	}
	if err := repo.ReplaceFiles(ctx, torrentID, files); err != nil {
		return err
	}
	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		return errors.New("torrent name missing")
	}
	if err := repo.UpdateTorrentMeta(ctx, torrentID, name, parsed.TotalSize, len(parsed.Files), "ready", parsed.Comment, filesMeta); err != nil {
		return err
	}
	if err := enqueueVectorizeIfEnabled(ctx, repo, q, torrentID); err != nil {
		return err
	}
	return nil
}

func enqueueVectorizeIfEnabled(ctx context.Context, repo *repository.Repository, q *queue.Queue, torrentID uuid.UUID) error {
	if q == nil {
		return nil
	}
	settings, err := LoadSettings(ctx, repo)
	if err != nil {
		return err
	}
	if !settings.AIEnabled || !settings.MethodEnabled("vector") {
		return nil
	}
	if err := q.EnsureStream(ctx); err != nil {
		return err
	}
	return q.PublishVectorize(ctx, queue.VectorizeTask{
		Type:      "vectorize_torrent",
		TorrentID: torrentID.String(),
		Attempt:   1,
	})
}
