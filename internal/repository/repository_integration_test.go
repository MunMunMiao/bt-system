//go:build integration

package repository

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"bt-system/internal/db"
	"bt-system/internal/model"
)

func TestRepository_SearchFTSAndVector(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx := context.Background()
	conn := db.New(dsn)
	t.Cleanup(func() { _ = conn.Close() })

	if err := applyMigrations(ctx, conn); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	repo := New(conn)
	if err := resetData(ctx, conn); err != nil {
		t.Fatalf("reset data: %v", err)
	}

	now := time.Now().UTC()
	t1 := model.Torrent{
		ID:        uuid.New(),
		InfoHash:  []byte("hash-one-1234567890"),
		Name:      "Show S01E01 Pilot",
		TotalSize: 123,
		FileCount: 1,
		Status:    "ready",
		Files:     []model.FileMeta{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	t2 := model.Torrent{
		ID:        uuid.New(),
		InfoHash:  []byte("hash-two-1234567890"),
		Name:      "Another Title",
		TotalSize: 456,
		FileCount: 2,
		Status:    "ready",
		Files:     []model.FileMeta{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := repo.UpsertTorrent(ctx, &t1); err != nil {
		t.Fatalf("insert t1: %v", err)
	}
	if _, err := repo.UpsertTorrent(ctx, &t2); err != nil {
		t.Fatalf("insert t2: %v", err)
	}
	if err := repo.ReplaceTorrentEmbeddings(ctx, t1.ID, []model.TorrentEmbedding{
		{
			TorrentID:  t1.ID,
			ChunkIndex: 0,
			ChunkHash:  "chunk-1",
			ChunkText:  "vector t1",
			Embedding:  makeVector(0, 1536),
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	}); err != nil {
		t.Fatalf("insert t1 embedding: %v", err)
	}
	if err := repo.ReplaceTorrentEmbeddings(ctx, t2.ID, []model.TorrentEmbedding{
		{
			TorrentID:  t2.ID,
			ChunkIndex: 0,
			ChunkHash:  "chunk-2",
			ChunkText:  "vector t2",
			Embedding:  makeVector(1, 1536),
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	}); err != nil {
		t.Fatalf("insert t2 embedding: %v", err)
	}

	fts, err := repo.SearchTorrentsFTS(ctx, SearchParams{Query: "S01E01", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("fts search: %v", err)
	}
	if len(fts) == 0 {
		t.Fatal("expected fts match, got none")
	}

	vector, err := repo.SearchTorrentsVector(ctx, SearchParams{Query: "vector", Page: 1, PageSize: 10}, makeVector(0, 1536), 0.0)
	if err != nil {
		t.Fatalf("vector search: %v", err)
	}
	if len(vector) == 0 {
		t.Fatal("expected vector results, got none")
	}
	if vector[0].ID != t1.ID {
		t.Fatalf("expected t1 to rank first, got %s", vector[0].ID)
	}
}

func applyMigrations(ctx context.Context, conn *bun.DB) error {
	base := filepath.Join("..", "..")
	files := []string{
		filepath.Join(base, "migrations", "001_init.sql"),
		filepath.Join(base, "migrations", "005_align_a_md.sql"),
		filepath.Join(base, "migrations", "006_add_comment_files_embeddings.sql"),
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, string(data)); err != nil {
			return err
		}
	}
	return nil
}

func resetData(ctx context.Context, conn *bun.DB) error {
	_, err := conn.ExecContext(ctx, `
TRUNCATE TABLE torrent_files RESTART IDENTITY CASCADE;
TRUNCATE TABLE torrent_embeddings RESTART IDENTITY CASCADE;
TRUNCATE TABLE torrents RESTART IDENTITY CASCADE;
`)
	return err
}

func makeVector(index, size int) model.Vector {
	out := make(model.Vector, size)
	if index >= 0 && index < size {
		out[index] = 1.0
	}
	return out
}
