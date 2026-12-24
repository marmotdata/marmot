package sample

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/crypto"
)

// SettingKey is the instance setting that holds what the load made and, once it is removed, who loaded and who removed it.
const SettingKey = "sample"

// lock is held in Postgres by whichever replica loads or removes the sample, and ends with that replica.
const lock = 0x73616d706c65

// State says whether the sample is there.
type State string // @name SampleState

const (
	Absent  State = "absent"
	Loading State = "loading"
	Loaded  State = "loaded"
	// Removing is also what a removal that was cut short leaves, until the next start finishes it.
	Removing State = "removing"
)

var (
	ErrBusy     = errors.New("the sample is being loaded or removed")
	ErrLoaded   = errors.New("the sample is already loaded")
	ErrNotEmpty = errors.New("the catalog already holds something else")
	ErrAbsent   = errors.New("the sample is not loaded")
)

// Installer puts a core plugin in place. *updates.Manager satisfies it.
type Installer interface {
	EnsureInstalled(ctx context.Context, name, source, by string) error
}

// Deps is what the sample is put in with: the same services a person's own changes go through.
type Deps struct {
	DB        *pgxpool.Pool
	Server    Server
	Assets    asset.Service
	Details   *assetdetail.Store
	Docs      *docs.Service
	Glossary  glossary.Service
	Knowledge knowledge.Service
	Lineage   lineage.Service
	Pipelines *runs.ScheduleService
	Teams     *team.Service
	Encryptor *crypto.Encryptor
	// Plugins is nil where plugins are only ever put in place by hand.
	Plugins Installer
	// Ready is closed once the plugins are loaded.
	Ready <-chan struct{}
}

type Sample struct {
	Deps
	settings settings.Store
	// retrying is true while Start waits to try again.
	retrying atomic.Bool
	// stopWait is how long removal waits for a run of the sample's pipeline that is already writing, which takes a fraction of a second. After it the run counts as dead: a Marmot that was stopped while it wrote.
	stopWait time.Duration
}

func New(d Deps) *Sample {
	return &Sample{Deps: d, settings: settings.NewPostgresStore(d.DB), stopWait: 10 * time.Second}
}

// record is what SettingKey holds. Each thing is written down before it is made and again with its id, so whatever stops a load can be cleared up after.
type record struct {
	State    State      `json:"state"`
	LoadedBy string     `json:"loaded_by,omitempty"`
	LoadedAt *time.Time `json:"loaded_at,omitempty"`
	// Finished is when the database's clock said the load was done, so what was written on the sample since is someone else's.
	Finished *time.Time `json:"finished,omitempty"`
	// Host and Port are the sample's server as its pipeline knows it.
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
	// Failed is set when the last load or removal failed. The state then says how far it came.
	Failed    bool       `json:"failed,omitempty"`
	RemovedBy string     `json:"removed_by,omitempty"`
	RemovedAt *time.Time `json:"removed_at,omitempty"`

	Pipeline string   `json:"pipeline,omitempty"`
	Teams    []string `json:"teams,omitempty"`
	Terms    []string `json:"terms,omitempty"`
	// Assets are also what telemetry leaves out of its counts.
	Assets []string `json:"assets,omitempty"`
	Making *making  `json:"making,omitempty"`
	// Found are the assets its pipeline found after the load, noted when a removal begins.
	Found []string `json:"found,omitempty"`

	// MRNs are what the assets were called, kept until the last look after a removal, because the history left behind is only found by them.
	MRNs []string `json:"mrns,omitempty"`
	// Runs are the pipeline's own runs, by which the notices about them are found.
	Runs []string `json:"runs,omitempty"`
	// Gone are the ids of a sample that was removed so shortly before this one was loaded that something may still name them.
	Gone []string `json:"gone,omitempty"`
}

// making is a thing about to be made, by the name it can be found by. Since is a moment of the database's clock before it.
type making struct {
	Kind  string    `json:"kind"`
	Name  string    `json:"name"`
	Since time.Time `json:"since"`
}

// things are the ids of all that was made, which nothing else can have.
func (r *record) things() []string { return slices.Concat(r.Assets, r.Found, r.Terms, r.Teams, r.Gone) }

// Status is the sample as the console shows it.
type Status struct {
	State State `json:"state"`
	// Failed is true when the last load or removal did not work or was cut short, whatever the state is, and nothing is under way. It can be asked for again, and the reason is in Marmot's log.
	Failed    bool       `json:"failed"`
	Source    string     `json:"source"`
	Questions []Question `json:"questions"`
	// Ties are things people made that lean on the sample, twenty at most, for whoever is about to remove it.
	Ties []Tie `json:"ties"`
} // @name SampleStatus

// Status reads how things stand. The questions and ties are only there while the sample is loaded.
func (s *Sample) Status(ctx context.Context) (*Status, error) {
	r, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	if s.retrying.Load() && r.State != Loaded && r.RemovedAt == nil {
		r.State, r.Failed = Loading, false
	} else if r.State == Loading || r.State == Removing {
		if r.Failed, err = s.nobody(ctx); err != nil {
			return nil, err
		}
	}
	st := &Status{State: r.State, Failed: r.Failed, Source: Source, Questions: []Question{}, Ties: []Tie{}}
	if r.State != Loaded {
		return st, nil
	}
	c, err := readCatalog(*r.LoadedAt)
	if err != nil {
		return nil, err
	}
	st.Questions = c.Questions
	st.Ties, err = s.ties(ctx, r)
	return st, err
}

// Start loads the sample into a Marmot that has never had it and holds nothing yet, and finishes a removal or clears up a load that was cut short. It tries a few times, since the sample's Postgres and the plugin's download may come later than Marmot. It returns when it is done or ctx ends.
func (s *Sample) Start(ctx context.Context) {
	defer s.retrying.Store(false)
	for wait := time.Second; ; wait *= 2 {
		err := s.start(ctx)
		switch {
		case err == nil, errors.Is(err, ErrLoaded), ctx.Err() != nil:
			return
		case errors.Is(err, ErrNotEmpty):
			log.Info().Msg("The sample company is not loaded, because the catalog already holds something")
			return
		case wait > time.Minute, errors.Is(err, errShared), errors.Is(err, errOthers), errors.Is(err, errTaken):
			log.Error().Err(err).Msg("Gave up on the sample company")
			return
		}
		log.Warn().Err(err).Msg("The sample company is not as it should be yet; trying again")
		s.retrying.Store(true)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *Sample) start(ctx context.Context) error {
	r, err := s.read(ctx)
	if err != nil {
		return err
	}
	if r.State == Removing {
		err := s.Remove(ctx, r.RemovedBy)
		if errors.Is(err, ErrAbsent) {
			return nil
		}
		return err
	}
	if r.RemovedAt != nil {
		if r.MRNs != nil {
			go s.sweepLate(r)
		}
		// Its server may not have answered when the rest was removed.
		return s.alone(ctx, func(pgx.Tx) error { return s.Server.Drop(ctx) })
	}
	return s.Load(ctx, "Marmot")
}

// Load puts the sample in. It is refused with ErrLoaded, ErrBusy or ErrNotEmpty, and a load that fails takes back what it made.
func (s *Sample) Load(ctx context.Context, by string) error {
	select {
	case <-s.Ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.alone(ctx, func(held pgx.Tx) error {
		old, err := s.read(ctx)
		if err != nil {
			return err
		}
		if old.State == Loaded {
			return ErrLoaded
		}
		// Nobody holds the lock, so whoever was at it has stopped half way.
		if old.State != Absent {
			if err := s.undo(ctx, old); err != nil {
				return err
			}
		}
		if err := s.empty(ctx); err != nil {
			if old.State != Absent {
				err = errors.Join(err, s.write(ctx, &record{State: Absent, Failed: true}))
			}
			return err
		}
		now := time.Now().UTC()
		r := &record{State: Loading, LoadedBy: by, LoadedAt: &now, Host: s.Server.Host, Port: s.Server.Port}
		if old.State == Absent {
			r.Gone, r.MRNs = old.things(), old.MRNs
		}
		if err := s.write(ctx, r); err != nil {
			return err
		}
		if err := s.load(ctx, held, r); err != nil {
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			if undone := s.undo(undo, r); undone != nil {
				r.Failed = true
				return errors.Join(err, undone, s.write(undo, r))
			}
			after := &record{State: Absent, Failed: true}
			// One that was removed before stays one that a start does not bring back.
			if old.State == Absent && old.RemovedAt != nil {
				after = old
				after.Failed = true
			}
			return errors.Join(err, s.write(undo, after))
		}
		r.State = Loaded
		if err := s.DB.QueryRow(ctx, "SELECT clock_timestamp(), $2::text[] || (SELECT array_agg(mrn::text) FROM assets WHERE id::text = ANY($1))", r.Assets, append([]string{}, r.MRNs...)).Scan(&r.Finished, &r.MRNs); err != nil {
			return err
		}
		if err := s.write(ctx, r); err != nil {
			return err
		}
		log.Info().Str("source", Source).Msg("Loaded the sample company")
		return nil
	})
}

// alone runs fn while no other replica or request loads or removes the sample. The lock is a transaction's, so it is given back however this process ends.
func (s *Sample) alone(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var got bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", int64(lock)).Scan(&got); err != nil {
		return err
	}
	if !got {
		return ErrBusy
	}
	return fn(tx)
}

// nobody says whether the lock is free, which with a load or a removal on record means that it was cut short.
func (s *Sample) nobody(ctx context.Context) (bool, error) {
	var free bool
	err := s.DB.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND (classid::bigint << 32) | objid::bigint = $1)`, int64(lock)).Scan(&free)
	return free, err
}

func (s *Sample) read(ctx context.Context) (*record, error) {
	r := &record{}
	if _, err := s.settings.Get(ctx, SettingKey, r); err != nil {
		return nil, err
	}
	if r.State == "" {
		r.State = Absent
	}
	return r, nil
}

func (s *Sample) write(ctx context.Context, r *record) error {
	return s.settings.Set(ctx, SettingKey, r, "")
}

// empty returns ErrNotEmpty when the catalog holds anything a person or a pipeline put there.
func (s *Sample) empty(ctx context.Context) error {
	var full bool
	if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assets) OR EXISTS (SELECT 1 FROM ingestion_schedules) OR EXISTS (SELECT 1 FROM glossary_terms WHERE deleted_at IS NULL)
		OR EXISTS (SELECT 1 FROM teams) OR EXISTS (SELECT 1 FROM data_products)`).Scan(&full); err != nil {
		return fmt.Errorf("looking whether the catalog is empty: %w", err)
	}
	if full {
		return ErrNotEmpty
	}
	return nil
}
