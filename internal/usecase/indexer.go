package usecase

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"bt-system/internal/model"
	"bt-system/internal/repository"
	"bt-system/internal/torrent"
)

type IndexerUsecase struct {
	Repo *repository.Repository
}

func (u *IndexerUsecase) Index(ctx context.Context, torrentID uuid.UUID) error {
	if u.Repo == nil {
		return errors.New("indexer dependencies not configured")
	}
	torrentRow, err := u.Repo.GetTorrent(ctx, torrentID)
	if err != nil {
		return err
	}
	if len(torrentRow.RawFile) == 0 {
		return errors.New("torrent raw file missing")
	}
	parsed, err := torrent.Parse(torrentRow.RawFile)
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
	if err := u.Repo.ReplaceFiles(ctx, torrentID, files); err != nil {
		return err
	}
	return u.Repo.UpdateTorrentMeta(ctx, torrentID, parsed.Name, parsed.TotalSize, len(parsed.Files), "ready", parsed.Comment, filesMeta)
}
