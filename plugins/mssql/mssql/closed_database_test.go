package mssql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// standIn answers every query with the same rows in place of a server.
type standIn struct {
	columns []string
	rows    [][]driver.Value
}

func (s *standIn) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *standIn) Driver() driver.Driver                        { return nil }
func (s *standIn) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (s *standIn) Close() error                                 { return nil }
func (s *standIn) Begin() (driver.Tx, error)                    { return nil, driver.ErrSkip }
func (s *standIn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &standInRows{standIn: s}, nil
}

type standInRows struct {
	*standIn
	next int
}

func (r *standInRows) Columns() []string { return r.columns }
func (r *standInRows) Next(dest []driver.Value) error {
	if r.next == len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.next])
	r.next++
	return nil
}

func TestADatabaseTheLoginCannotOpenIsStillThere(t *testing.T) {
	row := func(name string, canOpen int64) []driver.Value {
		return []driver.Value{name, int64(5), time.Now(), "Latin1_General_CI_AS", "ONLINE", "FULL", "sa", canOpen}
	}
	s := &Source{db: sql.OpenDB(&standIn{
		columns: []string{"name", "database_id", "create_date", "collation_name", "state_desc", "recovery_model_desc", "owner", "can_open"},
		rows:    [][]driver.Value{row("hr", 0), row("master", 0), row("shop", 1)},
	})}
	_, err := s.Validate(minimalConfig())
	require.NoError(t, err)
	databases, err := s.queryDatabases(t.Context())
	require.NoError(t, err)

	databases = s.selectDatabases(databases)

	assert.Equal(t, []string{"hr", "shop"}, databaseNames(databases), "master is left out on purpose")
	assert.False(t, databases[0].CanOpen)
	assert.True(t, databases[1].CanOpen)
	sent := s.closedDatabaseAsset(databases[0], serverInfo{})
	assert.Equal(t, assetMRN(s.config, "Database", "hr"), *sent.MRN)
	assert.NotContains(t, sent.Metadata, "table_count", "it was not counted")
}
