package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"bt-system/internal/model"
)

type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) UpsertTorrent(ctx context.Context, torrent *model.Torrent) (*model.Torrent, error) {
	res, err := r.db.NewInsert().Model(torrent).
		On("CONFLICT (infohash) DO NOTHING").
		Returning("*").
		Exec(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if rows > 0 {
		return torrent, nil
	}
	var existing model.Torrent
	if err := r.db.NewSelect().Model(&existing).Where("infohash = ?", torrent.InfoHash).Scan(ctx); err != nil {
		return nil, err
	}
	return &existing, nil
}

func (r *Repository) EnsureTorrentPending(ctx context.Context, infohash []byte, name string, description *string) (*model.Torrent, bool, error) {
	if name == "" {
		return nil, false, errors.New("name is required")
	}
	candidate := &model.Torrent{
		ID:          uuid.New(),
		InfoHash:    infohash,
		Name:        name,
		Description: description,
		Files:       []model.FileMeta{},
		TotalSize:   0,
		FileCount:   0,
		Status:      "pending",
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
	stored, err := r.UpsertTorrent(ctx, candidate)
	if err != nil {
		return nil, false, err
	}
	created := stored.ID == candidate.ID
	return stored, created, nil
}

func (r *Repository) GetTorrent(ctx context.Context, id uuid.UUID) (*model.Torrent, error) {
	torrent := new(model.Torrent)
	if err := r.db.NewSelect().Model(torrent).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return torrent, nil
}

func (r *Repository) GetTorrentByInfohash(ctx context.Context, infohash []byte) (*model.Torrent, error) {
	torrent := new(model.Torrent)
	if err := r.db.NewSelect().Model(torrent).Where("infohash = ?", infohash).Scan(ctx); err != nil {
		return nil, err
	}
	return torrent, nil
}

func (r *Repository) UpdateTorrentRawFile(ctx context.Context, id uuid.UUID, raw []byte) error {
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("raw_file = ?", raw).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) UpdateTorrentRawFileByInfohash(ctx context.Context, infohash []byte, raw []byte) (*model.Torrent, error) {
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("raw_file = ?", raw).
		Set("updated_at = ?", time.Now()).
		Where("infohash = ?", infohash).
		Exec(ctx)
	if err != nil {
		return nil, err
	}
	return r.GetTorrentByInfohash(ctx, infohash)
}

func (r *Repository) UpdateTorrentStats(ctx context.Context, id uuid.UUID, name string, totalSize int64, fileCount int, status string) error {
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("name = ?", name).
		Set("total_size = ?", totalSize).
		Set("file_count = ?", fileCount).
		Set("status = ?", status).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) UpdateTorrentMeta(ctx context.Context, id uuid.UUID, name string, totalSize int64, fileCount int, status string, comment *string, files []model.FileMeta) error {
	if files == nil {
		files = []model.FileMeta{}
	}
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("name = ?", name).
		Set("total_size = ?", totalSize).
		Set("file_count = ?", fileCount).
		Set("status = ?", status).
		Set("comment = ?", comment).
		Set("files = ?", files).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) UpdateTorrentStatus(ctx context.Context, id uuid.UUID, status string) error {
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("status = ?", status).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) UpdateTorrentEmbedding(ctx context.Context, id uuid.UUID, embedding model.Vector) error {
	_, err := r.db.NewUpdate().Model((*model.Torrent)(nil)).
		Set("embedding = ?", embedding).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) GetEmbeddingDimension(ctx context.Context) (int, error) {
	return r.getVectorDimension(ctx, "torrents", "embedding")
}

func (r *Repository) getVectorDimension(ctx context.Context, table string, column string) (int, error) {
	var typ string
	query := fmt.Sprintf(
		"SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = '%s'::regclass AND attname = '%s' AND attnum > 0",
		table,
		column,
	)
	if err := r.db.NewRaw(query).Scan(ctx, &typ); err != nil {
		return 0, err
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return 0, errors.New("embedding column not found")
	}
	if typ == "vector" {
		return 0, nil
	}
	if strings.HasPrefix(typ, "vector(") && strings.HasSuffix(typ, ")") {
		raw := strings.TrimSuffix(strings.TrimPrefix(typ, "vector("), ")")
		if raw == "" {
			return 0, nil
		}
		val, err := strconv.Atoi(raw)
		if err != nil {
			return 0, err
		}
		return val, nil
	}
	return 0, fmt.Errorf("unexpected embedding type: %s", typ)
}

func (r *Repository) EnsureEmbeddingDimension(ctx context.Context, dim int) (bool, error) {
	if dim <= 0 {
		return false, nil
	}
	updated := false
	changed, err := r.ensureVectorColumnDimension(ctx, "torrents", "embedding", "torrents_embedding_idx", dim)
	if err != nil {
		return false, err
	}
	if changed {
		updated = true
	}
	changed, err = r.ensureVectorColumnDimension(ctx, "torrent_embeddings", "embedding", "torrent_embeddings_embedding_idx", dim)
	if err != nil {
		return updated, err
	}
	if changed {
		updated = true
	}
	return updated, nil
}

func (r *Repository) ensureVectorColumnDimension(ctx context.Context, table string, column string, indexName string, dim int) (bool, error) {
	current, err := r.getVectorDimension(ctx, table, column)
	if err != nil {
		return false, err
	}
	if current == dim {
		return false, nil
	}
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf("DROP INDEX IF EXISTS %s", indexName)); err != nil {
		return false, err
	}
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET %s = NULL", table, column)); err != nil {
		return false, err
	}
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE vector(%d)", table, column, dim)); err != nil {
		return false, err
	}
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s USING hnsw (%s vector_cosine_ops)", indexName, table, column)); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Repository) ReplaceFiles(ctx context.Context, torrentID uuid.UUID, files []model.TorrentFile) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewDelete().Model((*model.TorrentFile)(nil)).Where("torrent_id = ?", torrentID).Exec(ctx); err != nil {
			return err
		}
		if len(files) == 0 {
			return nil
		}
		_, err := tx.NewInsert().Model(&files).Exec(ctx)
		return err
	})
}

func (r *Repository) ReplaceTorrentEmbeddings(ctx context.Context, torrentID uuid.UUID, embeddings []model.TorrentEmbedding) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewDelete().Model((*model.TorrentEmbedding)(nil)).Where("torrent_id = ?", torrentID).Exec(ctx); err != nil {
			return err
		}
		if len(embeddings) == 0 {
			return nil
		}
		_, err := tx.NewInsert().Model(&embeddings).Exec(ctx)
		return err
	})
}

func (r *Repository) ListFiles(ctx context.Context, torrentID uuid.UUID) ([]model.TorrentFile, error) {
	var files []model.TorrentFile
	if err := r.db.NewSelect().Model(&files).Where("torrent_id = ?", torrentID).Order("idx ASC").Scan(ctx); err != nil {
		return nil, err
	}
	return files, nil
}

type SearchParams struct {
	Query    string
	Page     int
	PageSize int
}

type VectorSearchResult struct {
	model.Torrent `bun:",inherit"`
	Similarity    float32 `bun:"similarity" json:"similarity"`
}

func (r *Repository) SearchTorrentsFTS(ctx context.Context, params SearchParams) ([]model.Torrent, error) {
	var torrents []model.Torrent
	q := r.db.NewSelect().Model(&torrents).Where("status = ?", "ready")
	if params.Query == "" {
		return torrents, nil
	}
	q = q.Where("(to_tsvector('simple', translate(name, '._-/', '    ') || ' ' || translate(coalesce(description,''), '._-/', '    ') || ' ' || translate(coalesce(comment,''), '._-/', '    ')) || jsonb_to_tsvector('simple', coalesce(files, '[]'::jsonb), '[\"string\"]') @@ plainto_tsquery('simple', ?) OR name % ?)", params.Query, params.Query)
	pageSize, offset := paginate(params.Page, params.PageSize)
	q = q.Order("created_at DESC").Limit(pageSize).Offset(offset)
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	return torrents, nil
}

func (r *Repository) SearchTorrentsVector(ctx context.Context, params SearchParams, embedding model.Vector, minSimilarity float32) ([]VectorSearchResult, error) {
	var results []VectorSearchResult
	if len(embedding) == 0 || params.Query == "" {
		return results, nil
	}
	pageSize, offset := paginate(params.Page, params.PageSize)
	candidateLimit := pageSize * 20
	if candidateLimit < 50 {
		candidateLimit = 50
	}
	if minSimilarity < 0 {
		minSimilarity = 0
	}
	query := `
		SELECT t.*, agg.similarity
		FROM (
			SELECT torrent_id, MAX(similarity) AS similarity
			FROM (
				SELECT torrent_id, 1 - (embedding <=> ?) AS similarity
				FROM torrent_embeddings
				WHERE embedding IS NOT NULL
				ORDER BY embedding <=> ?
				LIMIT ?
			) ranked
			GROUP BY torrent_id
		) agg
		JOIN torrents t ON t.id = agg.torrent_id
		WHERE t.status = ? AND agg.similarity >= ?
		ORDER BY agg.similarity DESC
		LIMIT ? OFFSET ?
	`
	if err := r.db.NewRaw(query, embedding, embedding, candidateLimit, "ready", minSimilarity, pageSize, offset).Scan(ctx, &results); err != nil {
		return nil, err
	}
	return results, nil
}

func paginate(page, pageSize int) (int, int) {
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	if page <= 0 {
		page = 1
	}
	offset := (page - 1) * pageSize
	return pageSize, offset
}

func (r *Repository) ListBootstrapNodes(ctx context.Context, activeOnly bool) ([]model.BootstrapNode, error) {
	var nodes []model.BootstrapNode
	q := r.db.NewSelect().Model(&nodes)
	if activeOnly {
		q = q.Where("is_active = ?", true)
	}
	if err := q.Order("address ASC").Scan(ctx); err != nil {
		return nil, err
	}
	return nodes, nil
}

func (r *Repository) GetSetting(ctx context.Context, key string) (*model.SystemSetting, error) {
	setting := new(model.SystemSetting)
	if err := r.db.NewSelect().Model(setting).Where("key = ?", key).Scan(ctx); err != nil {
		return nil, err
	}
	return setting, nil
}

func (r *Repository) ListSettings(ctx context.Context, keys []string) ([]model.SystemSetting, error) {
	var settings []model.SystemSetting
	q := r.db.NewSelect().Model(&settings)
	if len(keys) > 0 {
		q = q.Where("key IN (?)", bun.In(keys))
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	return settings, nil
}

func (r *Repository) ListTorrentsMissingEmbedding(ctx context.Context, limit int) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	q := r.db.NewSelect().Model((*model.Torrent)(nil)).
		Column("id").
		Where("embedding IS NULL")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx, &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

func (r *Repository) UpsertSetting(ctx context.Context, setting *model.SystemSetting) error {
	setting.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(setting).
		On("CONFLICT (key) DO UPDATE").
		Set("value = EXCLUDED.value").
		Set("encrypted = EXCLUDED.encrypted").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *Repository) UpsertAgent(ctx context.Context, agent *model.Agent) (*model.Agent, error) {
	agent.UpdatedAt = time.Now()
	if agent.CreatedAt.IsZero() {
		agent.CreatedAt = agent.UpdatedAt
	}
	_, err := r.db.NewInsert().Model(agent).
		On("CONFLICT (device_id) DO UPDATE").
		Set("name = EXCLUDED.name").
		Set("region = EXCLUDED.region").
		Set("host_info = EXCLUDED.host_info").
		Set("session_key = EXCLUDED.session_key").
		Set("updated_at = EXCLUDED.updated_at").
		Set("last_seen_at = EXCLUDED.last_seen_at").
		Returning("*").
		Exec(ctx)
	if err != nil {
		return nil, err
	}
	return agent, nil
}

func (r *Repository) GetAgentBySession(ctx context.Context, sessionKey string) (*model.Agent, error) {
	agent := new(model.Agent)
	if err := r.db.NewSelect().Model(agent).Where("session_key = ?", sessionKey).Scan(ctx); err != nil {
		return nil, err
	}
	return agent, nil
}

func (r *Repository) UpdateAgentHeartbeat(ctx context.Context, agentID uuid.UUID) error {
	_, err := r.db.NewUpdate().Model((*model.Agent)(nil)).
		Set("last_seen_at = ?", time.Now()).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", agentID).
		Exec(ctx)
	return err
}

func (r *Repository) CreateAgentTask(ctx context.Context, task *model.AgentTask) error {
	if task.Status == "" {
		task.Status = "pending"
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = time.Now()
	}
	_, err := r.db.NewInsert().Model(task).Exec(ctx)
	return err
}

func (r *Repository) EnsureMetadataTask(ctx context.Context, infohashHex string, trackers []string) (bool, error) {
	infohashHex = strings.ToLower(strings.TrimSpace(infohashHex))
	if infohashHex == "" {
		return false, errors.New("infohash is required")
	}
	payloadData := map[string]any{"infohash": infohashHex}
	if len(trackers) > 0 {
		payloadData["trackers"] = trackers
	}
	payload, err := json.Marshal(payloadData)
	if err != nil {
		return false, err
	}
	created := false
	err = r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext(?))", infohashHex); err != nil {
			return err
		}
		count, err := tx.NewSelect().Model((*model.AgentTask)(nil)).
			Where("type = ?", "fetch_metadata").
			Where("status IN ('pending','processing')").
			Where("payload ->> 'infohash' = ?", infohashHex).
			Count(ctx)
		if err != nil {
			return err
		}
		if count > 0 {
			if len(trackers) > 0 {
				patch, err := json.Marshal(map[string]any{"trackers": trackers})
				if err != nil {
					return err
				}
				_, err = tx.NewUpdate().Model((*model.AgentTask)(nil)).
					Set("payload = payload || ?::jsonb", string(patch)).
					Where("type = ?", "fetch_metadata").
					Where("status IN ('pending','processing')").
					Where("payload ->> 'infohash' = ?", infohashHex).
					Exec(ctx)
				if err != nil {
					return err
				}
			}
			return nil
		}
		task := &model.AgentTask{
			Type:      "fetch_metadata",
			Payload:   payload,
			Status:    "pending",
			CreatedAt: time.Now(),
		}
		if _, err := tx.NewInsert().Model(task).Exec(ctx); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return created, nil
}

func (r *Repository) HasPendingMetadataTask(ctx context.Context, infohashHex string) (bool, error) {
	count, err := r.db.NewSelect().Model((*model.AgentTask)(nil)).
		Where("type = ?", "fetch_metadata").
		Where("status IN ('pending','processing')").
		Where("payload ->> 'infohash' = ?", infohashHex).
		Count(ctx)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *Repository) ClaimPendingTasks(ctx context.Context, agentID uuid.UUID, limit int) ([]model.AgentTask, error) {
	if limit <= 0 {
		limit = 10
	}
	var tasks []model.AgentTask
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := tx.NewSelect().Model(&tasks).
			Where("status = ?", "pending").
			Where("agent_id IS NULL OR agent_id = ?", agentID).
			Order("created_at ASC").
			Limit(limit).
			For("UPDATE SKIP LOCKED").
			Scan(ctx); err != nil {
			return err
		}
		if len(tasks) == 0 {
			return nil
		}
		now := time.Now()
		for i := range tasks {
			tasks[i].AgentID = &agentID
			tasks[i].Status = "processing"
			tasks[i].StartedAt = &now
		}
		for i := range tasks {
			if _, err := tx.NewUpdate().Model(&tasks[i]).
				Column("agent_id", "status", "started_at").
				WherePK().
				Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	return tasks, err
}

func (r *Repository) CompleteAgentTask(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	_, err := r.db.NewUpdate().Model((*model.AgentTask)(nil)).
		Set("status = ?", "completed").
		Set("completed_at = ?", now).
		Set("error_message = NULL").
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) CompleteAgentTaskForAgent(ctx context.Context, agentID uuid.UUID, id uuid.UUID) error {
	now := time.Now()
	res, err := r.db.NewUpdate().Model((*model.AgentTask)(nil)).
		Set("status = ?", "completed").
		Set("completed_at = ?", now).
		Set("error_message = NULL").
		Where("id = ?", id).
		Where("agent_id = ?", agentID).
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) FailAgentTask(ctx context.Context, id uuid.UUID, msg string) error {
	now := time.Now()
	_, err := r.db.NewUpdate().Model((*model.AgentTask)(nil)).
		Set("status = ?", "failed").
		Set("completed_at = ?", now).
		Set("error_message = ?", msg).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) FailAgentTaskForAgent(ctx context.Context, agentID uuid.UUID, id uuid.UUID, msg string) error {
	now := time.Now()
	res, err := r.db.NewUpdate().Model((*model.AgentTask)(nil)).
		Set("status = ?", "failed").
		Set("completed_at = ?", now).
		Set("error_message = ?", msg).
		Where("id = ?", id).
		Where("agent_id = ?", agentID).
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) ResetStaleTasks(ctx context.Context, staleAfter time.Duration) (int64, error) {
	cutoff := time.Now().Add(-staleAfter)
	res, err := r.db.NewUpdate().Model((*model.AgentTask)(nil)).
		Set("status = ?", "pending").
		Set("agent_id = NULL").
		Set("started_at = NULL").
		Where("status = ?", "processing").
		Where("started_at < ?", cutoff).
		Exec(ctx)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return affected, nil
}
