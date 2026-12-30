package risingwave

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChooseDatabase(t *testing.T) {
	refused := &pgconn.PgError{Code: "28000", Message: "no pg_hba.conf entry"}
	for name, c := range map[string]struct {
		tables map[string]bool
		errs   map[string]error
		list   []string
		want   string
	}{
		"the only database with tables":            {map[string]bool{"shop": true}, nil, []string{"dev", "shop"}, "shop"},
		"an empty database does not count":         {map[string]bool{"shop": true}, nil, []string{"dev", "scratch", "shop"}, "shop"},
		"several databases with tables":            {map[string]bool{"shop": true, "billing": true}, nil, []string{"billing", "dev", "shop"}, "dev"},
		"tables in dev keep queries there":         {map[string]bool{"dev": true, "shop": true}, nil, []string{"dev", "shop"}, "dev"},
		"no tables anywhere":                       {nil, nil, []string{"dev", "shop"}, "dev"},
		"a database that refuses the user is left": {map[string]bool{"shop": true}, map[string]error{"managed": refused}, []string{"managed", "dev", "shop"}, "shop"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := chooseDatabase("dev", "dev",
				func() ([]string, error) { return c.list, nil },
				func(database string) (bool, error) { return c.tables[database], c.errs[database] })
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

// A database that did not answer might hold tables, so nothing is chosen on a guess.
func TestChooseDatabaseFailsWhenADatabaseDoesNotAnswer(t *testing.T) {
	_, err := chooseDatabase("dev", "dev",
		func() ([]string, error) { return []string{"billing", "shop"}, nil },
		func(database string) (bool, error) {
			if database == "billing" {
				return false, errors.New("i/o timeout")
			}
			return database == "shop", nil
		})
	require.ErrorContains(t, err, "i/o timeout")
}

func TestQueryDefaultsRunWhereTheyPlanned(t *testing.T) {
	var q queryDefaults
	answer := func(name string) func() (string, error) { return func() (string, error) { return name, nil } }

	got, err := q.database("a", true, answer("shop"))
	require.NoError(t, err)
	assert.Equal(t, "shop", got)

	got, _ = q.database("a", true, answer("dev"))
	assert.Equal(t, "shop", got, "a fresh choice is kept")

	q.chosen["a"] = chosenDatabase{name: "shop", at: time.Now().Add(-queryDefaultTTL - time.Second)}
	got, _ = q.database("a", false, answer("dev"))
	assert.Equal(t, "shop", got, "running a statement never moves it from the database it was planned in")
	got, _ = q.database("a", true, answer("dev"))
	assert.Equal(t, "dev", got, "planning looks again once the choice has aged")

	_, err = q.database("b", true, func() (string, error) { return "", errors.New("unreachable") })
	require.Error(t, err)
	got, _ = q.database("b", true, answer("shop"))
	assert.Equal(t, "shop", got, "a failure is not remembered")
}

func TestParseConfigTellsAnExplicitQueryDatabaseApart(t *testing.T) {
	for _, raw := range []map[string]any{{}, {"query_database": ""}} {
		raw["host"], raw["user"] = "db", "marmot"
		config, err := parseConfig(raw)
		require.NoError(t, err)
		assert.False(t, config.queryDatabaseSet)
	}
	config, err := parseConfig(map[string]any{"host": "db", "user": "marmot", "query_database": "dev"})
	require.NoError(t, err)
	assert.True(t, config.queryDatabaseSet, "dev set in the config is kept, whatever the server holds")
}

// The form fills in a field's default, which would then read as the person's own choice.
func TestQueryDatabaseHasNoFormDefault(t *testing.T) {
	for _, f := range Meta().ConfigSpec {
		if f.Name == "query_database" {
			assert.Nil(t, f.Default)
			return
		}
	}
	t.Fatal("no query_database field")
}

func TestExplainMissing(t *testing.T) {
	missing := fmt.Errorf("query: %w", &pgconn.PgError{Severity: "ERROR", Code: "42P01", Message: `relation "orders" does not exist`})
	err := explainMissing(missing, "dev")
	require.ErrorIs(t, err, missing)
	assert.ErrorContains(t, err, `run in the database "dev"`)
	assert.ErrorContains(t, err, "set Query database on the pipeline")

	crossDatabase := &pgconn.PgError{Code: "0A000", Message: `cross-database references are not implemented: "shop.public.orders"`}
	assert.ErrorContains(t, explainMissing(crossDatabase, "dev"), "Query database")

	syntax := &pgconn.PgError{Code: "42601", Message: "syntax error"}
	assert.Equal(t, error(syntax), explainMissing(syntax, "dev"))
}

// The database the config connects to is the person's own choice, so it comes before a search of the others, and only dev holding something keeps queries there.
func TestChooseDatabasePrefersTheConnectedOne(t *testing.T) {
	list := func() ([]string, error) { return nil, errors.New("not needed") }
	got, err := chooseDatabase("dev", "analytics", list, func(string) (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.Equal(t, "analytics", got)
	got, err = chooseDatabase("dev", "analytics", list, func(database string) (bool, error) { return database == "dev", nil })
	require.NoError(t, err)
	assert.Equal(t, "dev", got)
}
