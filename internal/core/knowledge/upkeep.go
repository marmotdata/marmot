package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/fault"
)

// marmot is who an entry's history names for what no person did.
const marmot = "Marmot"

const upkeepInterval = time.Hour

// checkEvery is how often the checks are looked at.
const checkEvery = 5 * time.Minute

// settle is how long upkeep waits for more changes, since a run of a pipeline makes many.
const settle = 5 * time.Second

// Upkeep keeps entries true to what they are about: hourly, and their checks every few minutes, on one replica at a time, and soon after an asset changes on the one that hears of it.
type Upkeep struct {
	entries Service
	db      *pgxpool.Pool
	tasks   []*background.SingletonTask
	settle  time.Duration

	mu      sync.Mutex
	changed map[string]bool
	wake    chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewUpkeep(entries Service, db *pgxpool.Pool) *Upkeep {
	return &Upkeep{entries: entries, db: db, settle: settle, changed: map[string]bool{}, wake: make(chan struct{}, 1)}
}

func (u *Upkeep) Start(ctx context.Context) {
	for _, task := range []background.SingletonConfig{
		{Name: "knowledge-upkeep", DB: u.db, Interval: upkeepInterval, InitialDelay: 2 * time.Minute, TaskFn: u.run},
		{Name: "knowledge-checks", DB: u.db, Interval: checkEvery, TaskFn: u.checks},
	} {
		t := background.NewSingletonTask(task)
		t.Start(ctx)
		u.tasks = append(u.tasks, t)
	}
	ctx, u.cancel = context.WithCancel(ctx)
	u.done = make(chan struct{})
	go u.follow(ctx)
}

// Stop ends what Start began. A change that was not looked at yet is found by the next hourly run.
func (u *Upkeep) Stop() {
	if u != nil && u.done != nil {
		for _, t := range u.tasks {
			t.Stop()
		}
		u.cancel()
		<-u.done
	}
}

func (u *Upkeep) run(ctx context.Context) error {
	n, err := u.entries.ExpireUnconfirmed(ctx, time.Now())
	if n > 0 {
		log.Info().Int("facts", n).Msg("Retired suggested facts nobody confirmed")
	}
	// The hourly run finds what no server heard of, such as a change the release before this one made
	return errors.Join(err, u.flag(ctx, ""))
}

// checks looks at the checks again, unless another replica did a moment ago.
func (u *Upkeep) checks(ctx context.Context) error {
	var due bool
	if err := u.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM knowledge_checks WHERE last_checked_at IS NULL OR last_checked_at < $1)`, time.Now().Add(-checkEvery*9/10)).Scan(&due); err != nil {
		return fmt.Errorf("reading when checks were looked at: %w", err)
	}
	if !due {
		return nil
	}
	return u.entries.EvaluateChecks(ctx, "")
}

func (u *Upkeep) flag(ctx context.Context, assetID string) error {
	n, err := u.entries.FlagStale(ctx, assetID)
	if n > 0 {
		log.Info().Int("facts", n).Msg("Flagged facts about something that changed")
	}
	return err
}

// AssetCreated also hears of an asset that is back in its source.
func (u *Upkeep) AssetCreated(_ context.Context, a *asset.Asset) { u.note(a.ID) }

func (u *Upkeep) AssetUpdated(_ context.Context, a *asset.Asset, changed []string) {
	if slices.Contains(changed, asset.FieldSchema) || slices.Contains(changed, asset.FieldName) {
		u.note(a.ID)
	}
}

// AssetDeleted hears of an asset that left its source. The facts about one that is removed are flagged by the database.
func (u *Upkeep) AssetDeleted(_ context.Context, a *asset.Asset) { u.note(a.ID) }

// note returns at once, since it is called from inside a write.
func (u *Upkeep) note(assetID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.changed[assetID] = true
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func (u *Upkeep) follow(ctx context.Context) {
	defer close(u.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-u.wake:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(u.settle):
		}
		u.mu.Lock()
		changed := u.changed
		u.changed = map[string]bool{}
		u.mu.Unlock()
		for id := range changed {
			if err := fault.Try(nil, "Looking at the facts about a changed asset failed", func() error { return u.flag(ctx, id) }); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Str("asset_id", id).Msg("Could not tell which facts about a changed asset still hold")
			}
		}
	}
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
