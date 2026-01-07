package usecase

import (
	"context"
	"database/sql"
	"encoding/json"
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
			_ = u.Repo.UpdateTorrentRawFile(ctx, existing.ID, data)
			_ = u.Repo.UpdateTorrentStats(ctx, existing.ID, parsed.Name, parsed.TotalSize, len(parsed.Files), "pending")
			u.publishIndex(ctx, existing.ID)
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

	u.publishIndex(ctx, torrentModel.ID)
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
		_ = u.Queue.EnsureStream(ctx)
		_ = u.Queue.PublishIngest(ctx, queue.IngestTask{
			Type:        "magnet_ingest",
			InfoHash:    infohashHex,
			Source:      source,
			RequestedAt: time.Now().UTC().Format(time.RFC3339),
		})
		return infohashHex, nil
	}
	infohashBytes := magnet.InfoHash[:]
	_, _, _ = u.Repo.EnsureTorrentPending(ctx, infohashBytes, infohashHex, nil)
	pending, _ := u.Repo.HasPendingMetadataTask(ctx, infohashHex)
	if !pending {
		payload, _ := json.Marshal(map[string]string{"infohash": infohashHex})
		_ = u.Repo.CreateAgentTask(ctx, &model.AgentTask{Type: "fetch_metadata", Payload: payload, Status: "pending"})
	}
	return infohashHex, nil
}

func (u *IngestUsecase) publishIndex(ctx context.Context, torrentID uuid.UUID) {
	if u.Queue == nil {
		return
	}
	_ = u.Queue.EnsureStream(ctx)
	_ = u.Queue.PublishIndex(ctx, queue.IndexTask{
		Type:      "index_torrent",
		TorrentID: torrentID.String(),
		Attempt:   1,
	})
}
