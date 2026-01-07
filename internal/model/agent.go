package model

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type Agent struct {
	bun.BaseModel `bun:"table:agents"`

	ID         uuid.UUID       `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	DeviceID   string          `bun:"device_id,notnull,unique" json:"device_id"`
	Name       string          `bun:"name,notnull" json:"name"`
	Region     string          `bun:",nullzero" json:"region,omitempty"`
	HostInfo   json.RawMessage `bun:"type:jsonb,nullzero" json:"host_info,omitempty"`
	SessionKey string          `bun:",notnull" json:"-"`
	CreatedAt  time.Time       `bun:",nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt  time.Time       `bun:",nullzero,notnull,default:current_timestamp" json:"updated_at"`
	LastSeenAt time.Time       `bun:",nullzero" json:"last_seen_at,omitempty"`
}
