package asset

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Two write to an asset at once. The first has read it and stands still before it writes, and the second does all it can meanwhile. What both saved must be there.
func TestTwoWritesThatCrossBothStay(t *testing.T) {
	const pipeline = "run:p/postgresql"
	tag := func(tag string) func(*service, string) error {
		return func(s *service, id string) error { _, err := s.AddTag(context.Background(), id, tag); return err }
	}
	environment := func(s *service, id string) error {
		_, err := s.Update(context.Background(), id, UpdateInput{Environments: map[string]Environment{"live": {Name: "Live"}}})
		return err
	}
	untag := func(s *service, id string) error { _, err := s.RemoveTag(context.Background(), id, "raw"); return err }
	contribute := func(s *service, id string) error {
		_, err := s.Contribute(context.Background(), id, pipeline, RoleNative, ContributionFields{Name: new("orders"), Type: "Table", Description: new("New"), Tags: []string{"raw"}}, true)
		return err
	}
	for _, c := range []struct {
		name          string
		kept          bool
		first, second func(*service, string) error
		check         func(*testing.T, *Asset)
	}{
		{"a tag beside an environment", false, environment, tag("mine"), func(t *testing.T, a *Asset) {
			assert.ElementsMatch(t, []string{"raw", "mine"}, a.Tags)
			assert.Contains(t, a.Environments, "live")
		}},
		{"an environment beside a pipeline", false, contribute, environment, func(t *testing.T, a *Asset) {
			assert.Equal(t, new("New"), a.Description)
			assert.Contains(t, a.Environments, "live")
		}},
		{"a tag taken off beside a tag added, on an asset only people keep", true, tag("mine"), untag, func(t *testing.T, a *Asset) {
			assert.ElementsMatch(t, []string{"kept", "mine"}, a.Tags)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			svc := NewService(NewPostgresRepository(db, quietRecorder{})).(*service)
			_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'p')`)
			require.NoError(t, err)
			_, err = svc.Contribute(t.Context(), "a", pipeline, RoleNative, ContributionFields{Name: new("orders"), Type: "Table", Tags: []string{"raw"}}, true)
			require.NoError(t, err)
			if c.kept {
				require.NoError(t, tag("kept")(svc, "a"))
				left, err := svc.Withdraw(t.Context(), "a", pipeline)
				require.NoError(t, err)
				require.True(t, left.Written)
			}

			// The first statement that updates assets waits for the lock this session holds, before it locks a row itself.
			_, err = db.Exec(t.Context(), `CREATE SEQUENCE writes;
				CREATE FUNCTION wait_first() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF nextval('writes') = 1 THEN PERFORM pg_advisory_xact_lock(1); END IF; RETURN NULL; END $$;
				CREATE TRIGGER wait_first BEFORE UPDATE ON assets FOR EACH STATEMENT EXECUTE FUNCTION wait_first()`)
			require.NoError(t, err)
			hold, err := db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			_, err = hold.Exec(t.Context(), `SELECT pg_advisory_xact_lock(1)`)
			require.NoError(t, err)
			waiting := func(n int) bool {
				var now int
				require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&now))
				return now >= n
			}

			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- c.first(svc, "a") }()
			require.Eventually(t, func() bool { return waiting(1) }, 10*time.Second, 5*time.Millisecond, "the first stands still")
			go func() { second <- c.second(svc, "a") }()
			require.Eventually(t, func() bool { return len(second) == 1 || waiting(2) }, 10*time.Second, 5*time.Millisecond, "the second is through or waits")
			require.NoError(t, hold.Rollback(t.Context()))
			require.NoError(t, <-first)
			require.NoError(t, <-second)

			a, err := svc.Get(t.Context(), "a")
			require.NoError(t, err)
			c.check(t, a)
		})
	}
}
