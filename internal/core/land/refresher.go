package land

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

const (
	// every is how often changes that no run made are placed, and the least time between two passes.
	every = time.Minute
	// rest is how many times as long as a pass took is left before the next, so that a catalog in which runs end all the time isn't always at it.
	rest = 10
)

// Refresher keeps the land up to date with the catalog.
type Refresher struct {
	refresh func(context.Context) error
	// growing says whether there is no land worth keeping yet.
	growing func(context.Context) bool
	every   time.Duration
	wake    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
}

func NewRefresher(db *pgxpool.Pool) *Refresher {
	return &Refresher{refresh: func(ctx context.Context) error {
		if err := Refresh(ctx, db); err != nil {
			return err
		}
		return Mark(ctx, db)
	}, growing: func(ctx context.Context) bool {
		var yes bool
		return db.QueryRow(ctx, `SELECT state = '`+growing+`' FROM land_places WHERE parent_id IS NULL`).Scan(&yes) == nil && yes
	}, every: every, wake: make(chan struct{}, 1)}
}

// IngestionFinished has what a run changed placed. It returns at once.
func (r *Refresher) IngestionFinished(_ context.Context, run *plugin.Run) {
	if run == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Start works until Stop, beginning with what changed while no server ran.
func (r *Refresher) Start(ctx context.Context) {
	ctx, r.stop = context.WithCancel(ctx)
	r.done = make(chan struct{})
	go func() {
		defer close(r.done)
		for {
			began := time.Now()
			isGrowing, err := r.safely(ctx)
			if err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("Marmot could not place what changed in the catalog")
			}
			took := time.Since(began)
			// So little to place is done at once, so if it took long that was for a busy database, and somebody may be waiting for their first import
			if isGrowing {
				took = 0
			}
			free := began.Add(max(r.every, rest*took))
			tick := time.NewTimer(r.every)
			select {
			case <-ctx.Done():
				tick.Stop()
				return
			case <-r.wake:
			case <-tick.C:
			}
			tick.Stop()
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(free)):
			}
		}
	}()
}

func (r *Refresher) safely(ctx context.Context) (isGrowing bool, err error) {
	err = fault.Try(nil, "Placing what changed in the catalog failed", func() error {
		err := r.refresh(ctx)
		isGrowing = r.growing(ctx)
		return err
	})
	return isGrowing, err
}

// Stop ends what is under way and waits for it.
func (r *Refresher) Stop() {
	if r == nil || r.stop == nil {
		return
	}
	r.stop()
	<-r.done
}
