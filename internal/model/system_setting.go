package model

import (
	"time"

	"github.com/uptrace/bun"
)

type SystemSetting struct {
	bun.BaseModel `bun:"table:system_settings"`

	Key       string    `bun:"key,pk" json:"key"`
	Value     string    `bun:",notnull" json:"value"`
	Encrypted bool      `bun:",notnull" json:"encrypted"`
	UpdatedAt time.Time `bun:",nullzero,notnull,default:current_timestamp" json:"updated_at"`
}
