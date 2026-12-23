package knowledge

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
)

// marmot is who an entry's history names for what no person did.
const marmot = "Marmot"

const upkeepInterval = time.Hour

// Upkeep keeps entries true to what they are about, on one replica at a time.
type Upkeep struct {
	entries Service
	db      *pgxpool.Pool
	task    *background.SingletonTask
}

func NewUpkeep(entries Service, db *pgxpool.Pool) *Upkeep {
	return &Upkeep{entries: entries, db: db}
}

func (u *Upkeep) Start(ctx context.Context) {
	u.task = background.NewSingletonTask(background.SingletonConfig{
		Name: "knowledge-upkeep", DB: u.db, Interval: upkeepInterval, InitialDelay: 2 * time.Minute, TaskFn: u.run,
	})
	u.task.Start(ctx)
}

// Stop ends what Start began.
func (u *Upkeep) Stop() {
	if u != nil && u.task != nil {
		u.task.Stop()
	}
}

func (u *Upkeep) run(ctx context.Context) error {
	n, err := u.entries.ExpireUnconfirmed(ctx, time.Now())
	if n > 0 {
		log.Info().Int("facts", n).Msg("Retired suggested facts nobody confirmed")
	}
	return err
}

func (s *service) ExpireUnconfirmed(ctx context.Context, now time.Time) (int, error) {
	return s.repo.ExpireUnconfirmed(ctx, now)
}

// ExpireUnconfirmed keeps confirm_by, which is what says that nobody ever confirmed them.
func (r *PostgresRepository) ExpireUnconfirmed(ctx context.Context, now time.Time) (int, error) {
	tag, err := r.db.Exec(ctx, `
		WITH expired AS (
			UPDATE knowledge_entries SET status = 'retired', updated_by = $2, updated_at = NOW()
			WHERE state_rank = $3 AND confirm_by < $1::date
			RETURNING asset_id, confirm_by
		)
		INSERT INTO knowledge_status_events (asset_id, from_status, to_status, note, changed_by)
		SELECT asset_id, 'in_review', 'retired', 'Nobody confirmed it by ' || to_char(confirm_by, 'FMDD FMMonth YYYY') || '.', $2 FROM expired`,
		now.Format(dateLayout), marmot, waitingRank)
	if err != nil {
		return 0, fmt.Errorf("retiring unconfirmed facts: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
