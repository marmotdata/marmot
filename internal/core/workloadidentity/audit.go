package workloadidentity

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// MintRecord is one minted token as the audit keeps it: who it named, for
// which audience and operation, and its jti, never the token itself.
type MintRecord struct {
	MintedAt  time.Time
	JTI       string
	KeyID     string
	Kind      string
	Subject   string
	Audience  string
	Operation string
	Actor     string
}

// Auditor records every mint before the token leaves the issuer.
type Auditor interface {
	RecordMint(ctx context.Context, r MintRecord) error
}

// PostgresAudit appends mints to workload_identity_mints, which refuses
// updates and deletes.
type PostgresAudit struct {
	DB *pgxpool.Pool
}

// RecordMint appends one mint.
func (a PostgresAudit) RecordMint(ctx context.Context, r MintRecord) error {
	_, err := a.DB.Exec(ctx, `
		INSERT INTO workload_identity_mints (minted_at, jti, key_id, kind, subject, audience, operation, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		r.MintedAt, r.JTI, r.KeyID, r.Kind, r.Subject, r.Audience, r.Operation, r.Actor)
	if err != nil {
		return fmt.Errorf("appending to workload_identity_mints: %w", err)
	}
	return nil
}
