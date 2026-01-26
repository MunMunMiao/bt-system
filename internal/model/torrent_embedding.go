package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type TorrentEmbedding struct {
	bun.BaseModel `bun:"table:torrent_embeddings"`

	ID         uuid.UUID `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	TorrentID  uuid.UUID `bun:"type:uuid,notnull" json:"torrent_id"`
	ChunkIndex int       `bun:",notnull" json:"chunk_index"`
	ChunkHash  string    `bun:",notnull" json:"chunk_hash"`
	ChunkText  string    `bun:",notnull" json:"chunk_text"`
	Embedding  Vector    `bun:"embedding,type:vector(1536),nullzero" json:"-"`
	CreatedAt  time.Time `bun:",nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt  time.Time `bun:",nullzero,notnull,default:current_timestamp" json:"updated_at"`
}
