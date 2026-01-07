package model

import (
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type TorrentFile struct {
	bun.BaseModel `bun:"table:torrent_files"`

	ID        uuid.UUID `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	TorrentID uuid.UUID `bun:"type:uuid,notnull" json:"torrent_id"`
	Idx       int       `bun:",notnull" json:"idx"`
	Path      string    `bun:",notnull" json:"path"`
	Size      int64     `bun:",notnull" json:"size"`
}
