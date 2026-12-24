package postgresql

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckedValues(t *testing.T) {
	for definition, want := range map[string][]string{
		`CHECK ((status = ANY (ARRAY['open'::text, 'it''s paid'::text])))`:                                       {"open", "it's paid"},
		`CHECK (((status)::text = ANY ((ARRAY['a'::character varying, 'b'::character varying])::text[])))`:       {"a", "b"},
		`CHECK (((status)::text = ANY (ARRAY[('a'::character varying)::text, ('b'::character varying)::text])))`: {"a", "b"},
		`CHECK (((status = 'a'::text) OR (status = 'b'::text)))`:                                                 {"a", "b"},
		`CHECK ((status = 'a'::text))`:                            {"a"},
		`CHECK ((status = ANY (ARRAY[1, 2, '-1'::integer])))`:     {"1", "2", "-1"},
		`CHECK ((status = ANY (ARRAY['a'::text, NULL::text])))`:   nil,
		`CHECK ((status <> ALL (ARRAY['a'::text])))`:              nil,
		`CHECK (((status = 'a'::text) OR (other = 'b'::text)))`:   nil,
		`CHECK (((status = 'a'::text) AND (status = 'b'::text)))`: nil,
		`CHECK (((status = 'a'::text) OR (status IS NULL)))`:      nil,
		`CHECK ((lower(status) = 'a'::text))`:                     nil,
		`CHECK ((status = ANY (ARRAY['a'::citext])))`:             nil,
		`CHECK (((status)::character varying(3) = 'abc'::text))`:  nil,
		`CHECK ((status = ANY (ARRAY['a'::text]))) NOT VALID`:     nil,
		`CHECK ((NOT (status = 'a'::text)))`:                      nil,
		`CHECK ((status = lower('A'::text)))`:                     nil,
		`CHECK ((length(status) > 2))`:                            nil,
	} {
		assert.Equal(t, want, checkedValues(definition, "status"), definition)
	}
	assert.Equal(t, []string{"a"}, allowedValues("s", []string{"a", "b"}, []string{"CHECK ((s = 'a'::text))"}))
}

func TestAllowedValuesOfARealDatabase(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read the columns of a real PostgreSQL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer pool.Close()
	exec := func(s string) {
		t.Helper()
		_, err := pool.Exec(ctx, s)
		require.NoError(t, err)
	}
	exec(`DROP SCHEMA IF EXISTS allowed_values_test CASCADE; CREATE SCHEMA allowed_values_test`)
	defer exec(`DROP SCHEMA allowed_values_test CASCADE`)
	exec(`CREATE TYPE allowed_values_test.mood AS ENUM ('sad', 'it''s ok', 'happy')`)
	exec(`CREATE TABLE allowed_values_test.t (
		mood allowed_values_test.mood, status text CHECK (status IN ('open', 'paid')), code varchar(9) CHECK (code IN ('a', 'b')), "Odd Name" char(2) CHECK ("Odd Name" IN ('x', 'yy')),
		level smallint CHECK (level IN (1, 2, -1)), one text CHECK (one = 'x' OR one = 'y'), free text, long text CHECK (length(long) < 5), nullish text CHECK (nullish IN ('a', NULL)),
		a text, b text, CHECK (a IN ('x') OR b IN ('y')))`)
	exec(`ALTER TABLE allowed_values_test.t ADD CONSTRAINT later CHECK (free IN ('q')) NOT VALID`)

	columns, err := (&Source{pool: pool}).getBulkColumnInfo(ctx, []struct{ schema, table string }{{"allowed_values_test", "t"}})
	require.NoError(t, err)
	raw, err := json.Marshal(columns["allowed_values_test.t"])
	require.NoError(t, err)
	var read []struct {
		Name    string   `json:"column_name"`
		Allowed []string `json:"allowed_values"`
	}
	require.NoError(t, json.Unmarshal(raw, &read))
	got := map[string][]string{}
	for _, c := range read {
		if c.Allowed != nil {
			got[c.Name] = c.Allowed
		}
	}
	assert.Equal(t, map[string][]string{"mood": {"sad", "it's ok", "happy"}, "status": {"open", "paid"}, "code": {"a", "b"}, "Odd Name": {"x", "yy"}, "level": {"1", "2", "-1"}, "one": {"x", "y"}}, got)
}
