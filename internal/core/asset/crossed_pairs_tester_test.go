package asset

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Written by a tester who did not write the change.

// crossed is one way to write to an asset, and what shows that it was kept.
type crossed struct {
	name  string
	write func(ctx context.Context, s *service, id string) error
	kept  func(a *Asset) bool
}

func pairsOf(db *pgxpool.Pool) []crossed {
	has := func(tag string) func(*Asset) bool { return func(a *Asset) bool { return slices.Contains(a.Tags, tag) } }
	return []crossed{
		{"tag", func(ctx context.Context, s *service, id string) error {
			_, err := s.AddTag(ctx, id, "mine")
			return err
		}, has("mine")},
		{"tag off", func(ctx context.Context, s *service, id string) error {
			_, err := s.RemoveTag(ctx, id, "raw")
			return err
		}, func(a *Asset) bool { return !slices.Contains(a.Tags, "raw") }},
		{"environment", func(ctx context.Context, s *service, id string) error {
			_, err := s.Update(ctx, id, UpdateInput{Environments: map[string]Environment{"live": {Name: "Live"}}})
			return err
		}, func(a *Asset) bool { return a.Environments["live"].Name == "Live" }},
		{"other environment", func(ctx context.Context, s *service, id string) error {
			_, err := s.Update(ctx, id, UpdateInput{Environments: map[string]Environment{"test": {Name: "Test"}}})
			return err
		}, func(a *Asset) bool { return a.Environments["test"].Name == "Test" }},
		{"source", func(ctx context.Context, s *service, id string) error {
			_, err := s.Update(ctx, id, UpdateInput{Sources: []AssetSource{{Name: "dbt", Priority: 1}}, SkipNotification: true})
			return err
		}, func(a *Asset) bool {
			return slices.ContainsFunc(a.Sources, func(s AssetSource) bool { return s.Name == "dbt" })
		}},
		{"other source", func(ctx context.Context, s *service, id string) error {
			_, err := s.Update(ctx, id, UpdateInput{Sources: []AssetSource{{Name: "trino", Priority: 1}}, SkipNotification: true})
			return err
		}, func(a *Asset) bool {
			return slices.ContainsFunc(a.Sources, func(s AssetSource) bool { return s.Name == "trino" })
		}},
		{"words", func(ctx context.Context, s *service, id string) error {
			_, err := s.Update(ctx, id, UpdateInput{UserDescription: new("My words")})
			return err
		}, func(a *Asset) bool {
			return a.UserDescription != nil && strings.Contains(*a.UserDescription, "My words")
		}},
		{"person by API", func(ctx context.Context, s *service, id string) error {
			_, err := s.Contribute(ctx, id, "api:user:ana", RoleManual, ContributionFields{ExternalLinks: []ExternalLink{{Name: "Wiki", URL: "https://example.com"}}, Tags: []string{"hers"}}, false)
			return err
		}, func(a *Asset) bool { return slices.Contains(a.Tags, "hers") && len(a.ExternalLinks) == 1 }},
		{"pipeline", func(ctx context.Context, s *service, id string) error {
			_, err := s.Contribute(ctx, id, "run:p/postgresql", RoleNative, ContributionFields{Name: new("orders"), Type: "Table", Description: new("New"), Tags: []string{"raw", "sent"}}, true)
			return err
		}, func(a *Asset) bool {
			return a.Description != nil && *a.Description == "New" && slices.Contains(a.Tags, "sent")
		}},
		{"second pipeline", func(ctx context.Context, s *service, id string) error {
			_, err := s.Contribute(ctx, id, "run:q/dbt", RoleFederated, ContributionFields{Type: "Table", Metadata: map[string]interface{}{"model": "m"}, Tags: []string{"second"}}, true)
			return err
		}, func(a *Asset) bool { return slices.Contains(a.Tags, "second") && a.Metadata["model"] == "m" }},
		{"withdrawal", func(ctx context.Context, s *service, id string) error {
			_, err := s.Withdraw(ctx, id, "run:old/trino")
			return err
		}, func(a *Asset) bool { return !slices.Contains(a.Tags, "going") }},
		{"move", func(ctx context.Context, s *service, id string) error {
			return s.MoveMRN(ctx, id, "mrn://asset/table/postgresql/moved."+id, "renamed")
		}, func(a *Asset) bool { return strings.Contains(*a.MRN, "moved.") }},
		{"merge into it", func(ctx context.Context, s *service, id string) error {
			_, err := s.Merge(ctx, "other"+id, id)
			return err
		}, has("others")},
		{"owner", func(ctx context.Context, _ *service, id string) error {
			// The statement AddAssetOwner of the teams runs.
			_, err := db.Exec(ctx, `WITH held AS (UPDATE assets SET updated_at = NOW() WHERE id = $1 RETURNING id)
				INSERT INTO asset_owners (asset_id, user_id) SELECT id, '00000000-0000-0000-0000-000000000001' FROM held`, id)
			return err
		}, func(a *Asset) bool {
			var n int
			_ = db.QueryRow(context.Background(), `SELECT count(*) FROM asset_owners WHERE asset_id = $1`, a.ID).Scan(&n)
			return n == 1
		}},
		{"tag mended", func(ctx context.Context, s *service, id string) error {
			_, err := s.TouchContribution(ctx, id, "run:p/postgresql")
			return err
		}, func(*Asset) bool { return true }},
	}
}

// Each way to write to an asset stands still just before it writes the asset, while each other one does all it can. Whatever was saved without an error must be there afterwards.
func TestTester_EveryTwoWritesThatCrossBothStay(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	s := NewService(NewPostgresRepository(db, quietRecorder{})).(*service)
	_, err := db.Exec(ctx, `INSERT INTO users (id, username, name) VALUES ('00000000-0000-0000-0000-000000000001', 'ana', 'Ana');
		CREATE SEQUENCE writes;
		CREATE FUNCTION wait_first() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF nextval('writes') = 1 THEN PERFORM pg_advisory_xact_lock(1); END IF; RETURN NULL; END $$`)
	require.NoError(t, err)
	waiting := func(n int) bool {
		var now int
		require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&now))
		return now >= n
	}
	ways := pairsOf(db)
	n := 0
	for _, first := range ways {
		for _, second := range ways {
			if first.name == second.name || first.name == "tag mended" {
				continue
			}
			n++
			id := fmt.Sprintf("a%d", n)
			t.Run(first.name+", then "+second.name, func(t *testing.T) {
				_, err := db.Exec(ctx, `DROP TRIGGER IF EXISTS wait_first ON assets`)
				require.NoError(t, err)
				for _, at := range []string{id, "other" + id} {
					_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', $2, 'Table', '{PostgreSQL}', 'p')`, at, "mrn://asset/table/postgresql/"+at)
					require.NoError(t, err)
				}
				for _, c := range []Contribution{
					{AssetID: id, Writer: "run:p/postgresql", Role: RoleNative, Fields: ContributionFields{Name: new("orders"), Type: "Table", Tags: []string{"raw"}}},
					{AssetID: id, Writer: "run:old/trino", Role: RoleNative, Fields: ContributionFields{Type: "Table", Tags: []string{"going"}}},
					{AssetID: "other" + id, Writer: "run:r/mysql", Role: RoleNative, Fields: ContributionFields{Type: "Table", Tags: []string{"others"}}},
				} {
					_, err := s.Contribute(ctx, c.AssetID, c.Writer, c.Role, c.Fields, true)
					require.NoError(t, err)
				}
				_, err = db.Exec(ctx, `ALTER SEQUENCE writes RESTART; CREATE TRIGGER wait_first BEFORE UPDATE ON assets FOR EACH STATEMENT EXECUTE FUNCTION wait_first()`)
				require.NoError(t, err)
				hold, err := db.Begin(ctx)
				require.NoError(t, err)
				defer func() { _ = hold.Rollback(context.Background()) }()
				_, err = hold.Exec(ctx, `SELECT pg_advisory_xact_lock(1)`)
				require.NoError(t, err)

				one, two := make(chan error, 1), make(chan error, 1)
				go func() { one <- first.write(context.Background(), s, id) }()
				require.Eventually(t, func() bool { return len(one) == 1 || waiting(1) }, 20*time.Second, 2*time.Millisecond)
				go func() { two <- second.write(context.Background(), s, id) }()
				require.Eventually(t, func() bool { return len(two) == 1 || waiting(2) }, 20*time.Second, 2*time.Millisecond)
				require.NoError(t, hold.Rollback(ctx))
				require.NoError(t, <-one, first.name)
				require.NoError(t, <-two, second.name)

				a, err := s.Get(ctx, id)
				require.NoError(t, err)
				assert.True(t, first.kept(a), "%s is lost: %+v", first.name, a)
				assert.True(t, second.kept(a), "%s is lost: %+v", second.name, a)
			})
		}
	}
	t.Logf("%d pairs", n)
}

// asking is an observer of every kind that reads the database again, as the real ones do, and counts what it is told.
type asking struct {
	db                 *pgxpool.Pool
	mu                 sync.Mutex
	notified, searched map[string]int
}

func (o *asking) read(id string) (tags []string) {
	if err := o.db.QueryRow(context.Background(), `SELECT tags FROM assets WHERE id = $1`, id).Scan(&tags); err != nil {
		panic(err)
	}
	return tags
}

func (o *asking) add(to map[string]int, what string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	to[what]++
}

func (o *asking) OnAssetCreated(context.Context, *Asset) {}
func (o *asking) OnAssetDeleted(context.Context, *Asset) {}
func (o *asking) OnAssetUpdated(_ context.Context, a *Asset, _ string, fields []string) {
	o.read(a.ID)
	for _, f := range fields {
		o.add(o.notified, f)
	}
}
func (o *asking) OnEntityChanged(_ context.Context, _, id string) { o.read(id); o.add(o.searched, id) }
func (o *asking) OnEntityDeleted(context.Context, string, string) {}

// Many write at once through a pool of one or two connections, with observers that need one too. Nobody may wait for a connection that a held asset keeps.
func TestTester_AFewConnectionsAreEnoughForManyWriters(t *testing.T) {
	big := pgtest.TempDB(t)
	for _, conns := range []int32{1, 2} {
		t.Run(fmt.Sprint(conns), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cfg := big.Config()
			cfg.MaxConns = conns
			db, err := pgxpool.NewWithConfig(ctx, cfg)
			require.NoError(t, err)
			defer db.Close()
			s := NewService(NewPostgresRepository(db, quietRecorder{})).(*service)
			o := &asking{db: db, notified: map[string]int{}, searched: map[string]int{}}
			s.SetNotificationObserver(o)
			s.SetSearchObserver(o)
			id := fmt.Sprintf("pool%d", conns)
			_, err = db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', $2, 'Table', '{PostgreSQL}', 'p')`, id, "mrn://asset/table/postgresql/"+id)
			require.NoError(t, err)
			const writers = 40
			errs := make(chan error, 3*writers)
			var wg sync.WaitGroup
			for i := range writers {
				wg.Go(func() { _, err := s.AddTag(ctx, id, fmt.Sprintf("t%d", i)); errs <- err })
				wg.Go(func() {
					_, err := s.Update(ctx, id, UpdateInput{Environments: map[string]Environment{fmt.Sprint(i): {Name: "e"}}})
					errs <- err
				})
				wg.Go(func() {
					_, err := s.Contribute(ctx, id, fmt.Sprintf("run:p%d/postgresql", i), RoleNative, ContributionFields{Type: "Table", Tags: []string{fmt.Sprintf("p%d", i)}}, false)
					errs <- err
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				assert.NoError(t, err)
			}
			a, err := s.Get(ctx, id)
			require.NoError(t, err)
			assert.Len(t, a.Tags, 2*writers)
			assert.Len(t, a.Environments, writers)
			assert.Zero(t, db.Stat().AcquiredConns(), "connections still out")
			assert.Equal(t, writers, o.notified[FieldEnvironments], "each environment is told once")
			assert.NotZero(t, o.searched[id])
		})
	}
}

// What the callers of an update tell apart: an asset that is gone, input that is wrong, and one who has gone away. None leaves a transaction open.
func TestTester_AHeldAssetIsLetGoWhateverHappens(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	s := NewService(NewPostgresRepository(db, quietRecorder{})).(*service)
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) VALUES ('a', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', '{raw}', 'p')`)
	require.NoError(t, err)
	free := func(t *testing.T) {
		t.Helper()
		require.Eventually(t, func() bool {
			var open int
			require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'`).Scan(&open))
			return open == 0 && db.Stat().AcquiredConns() == 0
		}, 10*time.Second, 10*time.Millisecond, "a transaction is still open")
		_, err := s.Update(ctx, "a", UpdateInput{UserDescription: new("still writable")})
		require.NoError(t, err)
	}
	words := UpdateInput{UserDescription: new("x")}

	for name, write := range map[string]func() error{
		"update":    func() error { _, err := s.Update(ctx, "none", words); return err },
		"no change": func() error { _, err := s.Update(ctx, "none", UpdateInput{}); return err },
		"contribute": func() error {
			_, err := s.Contribute(ctx, "none", "run:p/x", RoleNative, ContributionFields{Type: "Table"}, true)
			return err
		},
		"tag":        func() error { _, err := s.AddTag(ctx, "none", "x"); return err },
		"tag off":    func() error { _, err := s.RemoveTag(ctx, "none", "x"); return err },
		"recompute":  func() error { _, err := s.recompute(ctx, "none", true); return err },
		"merge":      func() error { _, err := s.Merge(ctx, "none", "a"); return err },
		"merge into": func() error { _, err := s.Merge(ctx, "a", "none"); return err },
	} {
		assert.ErrorIs(t, write(), ErrAssetNotFound, name)
	}
	free(t)

	t.Run("a panic", func(t *testing.T) {
		assert.Panics(t, func() { _ = s.repo.Hold(ctx, "a", func(Repository) error { panic("no") }) })
		free(t)
	})
	t.Run("an error undoes what was written", func(t *testing.T) {
		err := s.repo.Hold(ctx, "a", func(r Repository) error {
			a, err := r.Get(ctx, "a")
			require.NoError(t, err)
			a.Tags = []string{"wrong"}
			require.NoError(t, r.UpdateKeepingWords(ctx, a, false))
			return context.DeadlineExceeded
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		a, err := s.Get(ctx, "a")
		require.NoError(t, err)
		assert.Equal(t, []string{"raw"}, a.Tags)
		free(t)
	})
	t.Run("a caller that leaves while it waits", func(t *testing.T) {
		held, err := db.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = held.Rollback(context.Background()) }()
		_, err = held.Exec(ctx, `SELECT 1 FROM assets WHERE id = 'a' FOR UPDATE`)
		require.NoError(t, err)
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err = s.Update(short, "a", words)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotErrorIs(t, err, ErrAssetNotFound)
		require.NoError(t, held.Rollback(ctx))
		free(t)
	})
	t.Run("a caller that leaves while it holds", func(t *testing.T) {
		short, cancel := context.WithCancel(ctx)
		err := s.repo.Hold(short, "a", func(r Repository) error { cancel(); _, err := r.Get(short, "a"); return err })
		require.ErrorIs(t, err, context.Canceled)
		free(t)
	})
}
