package localrunner

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Querier is what reading the audit files' records needs: a pool or a single connection.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AuditFiles returns what the database knows of every audit file the local runners wrote, in the order they were started.
func AuditFiles(ctx context.Context, db Querier) ([]pluginserve.AuditFile, error) {
	rows, err := db.Query(ctx, `SELECT file, replica_id, prev_file, prev_head, head, lines FROM local_runner_audit ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing audit files: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[pluginserve.AuditFile])
}

// newAuditFile records a new file that follows from the last one anybody wrote anything to.
func (r *Runner) newAuditFile(ctx context.Context, name string) error {
	var prevFile, prevHead string
	err := r.opts.DB.QueryRow(ctx, `SELECT file, head FROM local_runner_audit WHERE head <> '' ORDER BY id DESC LIMIT 1`).Scan(&prevFile, &prevHead)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("finding the last audit file: %w", err)
	}
	if _, err := r.opts.DB.Exec(ctx, `INSERT INTO local_runner_audit (file, replica_id, prev_file, prev_head) VALUES ($1, $2, $3, $4)`, name, r.opts.Replica, prevFile, prevHead); err != nil {
		return fmt.Errorf("recording the audit file: %w", err)
	}
	return nil
}

// saveAuditHead records a file's last hash. It only moves forward, so a report that arrives late changes nothing.
func (r *Runner) saveAuditHead(ctx context.Context, name, head string, lines int64) error {
	_, err := r.opts.DB.Exec(ctx, `UPDATE local_runner_audit SET head = $2, lines = $3, updated_at = NOW() WHERE file = $1 AND lines < $3`, name, head, lines)
	return err
}
