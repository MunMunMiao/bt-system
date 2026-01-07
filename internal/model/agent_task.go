package model

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type AgentTask struct {
	bun.BaseModel `bun:"table:agent_tasks"`

	ID          uuid.UUID       `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	AgentID     *uuid.UUID      `bun:"type:uuid,nullzero" json:"agent_id,omitempty"`
	Type        string          `bun:",notnull" json:"type"`
	Payload     json.RawMessage `bun:"type:jsonb,notnull" json:"payload"`
	Status      string          `bun:",notnull" json:"status"`
	CreatedAt   time.Time       `bun:",nullzero,notnull,default:current_timestamp" json:"created_at"`
	StartedAt   *time.Time      `bun:",nullzero" json:"started_at,omitempty"`
	CompletedAt *time.Time      `bun:",nullzero" json:"completed_at,omitempty"`
	ErrorMsg    *string         `bun:"error_message,nullzero" json:"error_message,omitempty"`
}
