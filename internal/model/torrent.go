package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type FileMeta struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type Torrent struct {
	bun.BaseModel `bun:"table:torrents"`

	ID          uuid.UUID  `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	InfoHash    []byte     `bun:"infohash,type:bytea,unique,notnull" json:"-"`
	Name        string     `bun:",notnull" json:"name"`
	Description *string    `bun:",nullzero" json:"description,omitempty"`
	Comment     *string    `bun:",nullzero" json:"comment,omitempty"`
	Files       []FileMeta `bun:"files,type:jsonb" json:"files"`
	TotalSize   int64      `bun:",notnull" json:"total_size"`
	FileCount   int        `bun:",notnull" json:"file_count"`
	Status      string     `bun:",notnull" json:"status"`
	RawFile     []byte     `bun:"raw_file,type:bytea" json:"-"`
	Embedding   Vector     `bun:"embedding,type:vector(1536),nullzero" json:"-"`
	CreatedAt   time.Time  `bun:",nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt   time.Time  `bun:",nullzero,notnull,default:current_timestamp" json:"updated_at"`
}
