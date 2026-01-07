package model

import (
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type BootstrapNode struct {
	bun.BaseModel `bun:"table:bootstrap_nodes"`

	ID       uuid.UUID `bun:"type:uuid,pk,default:gen_random_uuid()" json:"id"`
	Address  string    `bun:",unique,notnull" json:"address"`
	IsActive bool      `bun:",notnull" json:"is_active"`
}
