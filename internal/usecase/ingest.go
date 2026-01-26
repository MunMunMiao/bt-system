package usecase

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"bt-system/internal/model"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/torrent"
)

type IngestUsecase struct {
	Repo  *repository.Repository
	Queue *queue.Queue
}

type UploadMeta struct {
	Description *string
}

func (u *IngestUsecase) Upload(ctx context.Context, data []byte, meta UploadMeta) (*model.Torrent, bool, error) {
	if u.Repo == nil {
		return nil, false, errors.New("ingest dependencies not configured")
	}
	parsed, err := torrent.Parse(data)
	if err != nil {
		return nil, false, err
	}
	if parsed.Name == "" {
		return nil, false, errors.New("torrent name missing")
	}

	if existing, err := u.Repo.GetTorrentByInfohash(ctx, parsed.InfoHash[:]); err == nil {
		if len(existing.RawFile) == 0 {
			if err := u.Repo.UpdateTorrentRawFile(ctx, existing.ID, data); err != nil {
				return nil, false, err
			}
			if err := ApplyTorrentMetadata(ctx, u.Repo, u.Queue, existing.ID, data); err != nil {
				return nil, false, err
			}
			updated, err := u.Repo.GetTorrent(ctx, existing.ID)
			if err != nil {
				return nil, false, err
			}
			existing = updated
		}
		return existing, false, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}

	name := strings.TrimSpace(parsed.Name)
	torrentModel := &model.Torrent{
		ID:          uuid.New(),
		InfoHash:    parsed.InfoHash[:],
		Name:        name,
		Description: meta.Description,
		Files:       []model.FileMeta{},
		TotalSize:   parsed.TotalSize,
		FileCount:   len(parsed.Files),
		Status:      "pending",
		RawFile:     data,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	inserted, err := u.Repo.UpsertTorrent(ctx, torrentModel)
	if err != nil {
		return nil, false, err
	}
	created := inserted.ID == torrentModel.ID && torrentModel.ID != uuid.Nil
	if inserted != nil {
		torrentModel = inserted
	}
	if err := ApplyTorrentMetadata(ctx, u.Repo, u.Queue, torrentModel.ID, data); err != nil {
		return nil, false, err
	}
	return torrentModel, created, nil
}

func (u *IngestUsecase) IngestMagnet(ctx context.Context, magnetURI string, source string) (string, error) {
	if u.Repo == nil {
		return "", errors.New("ingest dependencies not configured")
	}
	magnet, err := torrent.ParseMagnet(magnetURI)
	if err != nil {
		return "", err
	}
	infohashHex := magnet.InfoHash.HexString()
	if u.Queue != nil {
		if err := u.Queue.EnsureStream(ctx); err != nil {
			return "", err
		}
		if err := u.Queue.PublishIngest(ctx, queue.IngestTask{
			Type:        "magnet_ingest",
			InfoHash:    infohashHex,
			Trackers:    magnet.Trackers,
			Source:      source,
			RequestedAt: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			return "", err
		}
		return infohashHex, nil
	}
	infohashBytes := magnet.InfoHash[:]
	if _, _, err := u.Repo.EnsureTorrentPending(ctx, infohashBytes, infohashHex, nil); err != nil {
		return "", err
	}
	if _, err := u.Repo.EnsureMetadataTask(ctx, infohashHex, magnet.Trackers); err != nil {
		return "", err
	}
	return infohashHex, nil
}

func (u *IngestUsecase) publishIndex(ctx context.Context, torrentID uuid.UUID) error {
	if u.Queue == nil {
		return nil
	}
	if err := u.Queue.EnsureStream(ctx); err != nil {
		return err
	}
	return u.Queue.PublishIndex(ctx, queue.IndexTask{
		Type:      "index_torrent",
		TorrentID: torrentID.String(),
		Attempt:   1,
	})
}
