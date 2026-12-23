package oracle

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
)

// dictionary answers the constraint query by schema, as ALL_CONSTRAINTS would, and fails for a schema it does not hold.
type dictionary struct {
	schemas map[string][][]driver.Value
	asked   []string
}

func (d *dictionary) Connect(context.Context) (driver.Conn, error) { return dictionaryConn{d}, nil }
func (d *dictionary) Driver() driver.Driver                        { return nil }

type dictionaryConn struct{ d *dictionary }

func (dictionaryConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (dictionaryConn) Close() error                        { return nil }
func (dictionaryConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c dictionaryConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	owner := args[0].Value.(string)
	c.d.asked = append(c.d.asked, owner)
	rows, ok := c.d.schemas[owner]
	if !ok {
		return nil, errors.New("ORA-00942: table or view does not exist")
	}
	return &dictionaryRows{rows: rows}, nil
}

type dictionaryRows struct{ rows [][]driver.Value }

func (*dictionaryRows) Columns() []string { return make([]string, 10) }
func (*dictionaryRows) Close() error      { return nil }
func (r *dictionaryRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func constraintOf(owner, table, name, kind, column string, position int64, rOwner, rName any) []driver.Value {
	return []driver.Value{owner, table, name, kind, column, position, rOwner, rName, nil, "ENABLED"}
}

// resolveHR runs the foreign key step for a discovered schema HR with one table, EMPLOYEES.
func resolveHR(t *testing.T, d *dictionary) (*discovery, map[string]any, string) {
	t.Helper()
	db := sql.OpenDB(d)
	t.Cleanup(func() { _ = db.Close() })
	source := &Source{config: &Config{}, db: db}
	hr, err := source.listConstraints(t.Context(), "HR")
	assert.NoError(t, err)
	d.asked = nil
	mrn := "employees"
	run := &discovery{
		source: source, constraints: hr, edges: map[string]struct{}{},
		objects: map[objectRef]string{{Owner: "HR", Name: "EMPLOYEES"}: mrn},
		assets:  []pluginsdk.Asset{{MRN: &mrn, Metadata: map[string]any{}}},
	}
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged).Level(zerolog.WarnLevel)
	t.Cleanup(func() { log.Logger = before })
	run.addForeignKeyLineage(t.Context())
	return run, run.assets[0].Metadata, logged.String()
}

func TestForeignKeysIntoASchemaThatIsNotDiscovered(t *testing.T) {
	d := &dictionary{schemas: map[string][][]driver.Value{
		"HR": {
			constraintOf("HR", "EMPLOYEES", "A_SITE", "R", "SITE", 1, "GEO", "SITE_PK"),
			constraintOf("HR", "EMPLOYEES", "A_SITE", "R", "REGION", 2, "GEO", "SITE_PK"),
			constraintOf("HR", "EMPLOYEES", "B_TOWN", "R", "TOWN", 1, "GEO", "TOWN_UK"),
			constraintOf("HR", "EMPLOYEES", "C_PAY", "R", "PAY", 1, "PAYROLL", "PAY_PK"),
			constraintOf("HR", "EMPLOYEES", "D_TAX", "R", "TAX", 1, "TAXES", "TAX_PK"),
		},
		"GEO": {
			constraintOf("GEO", "SITES", "SITE_PK", "P", "ID", 1, nil, nil),
			constraintOf("GEO", "SITES", "SITE_PK", "P", "REGION_ID", 2, nil, nil),
			constraintOf("GEO", "TOWNS", "TOWN_UK", "U", "CODE", 1, nil, nil),
			constraintOf("GEO", "TOWNS", "TOWN_FK", "R", "BOSS", 1, "HR", "EMP_PK"),
		},
	}}
	run, metadata, logged := resolveHR(t, d)
	assert.Equal(t, []tableKey{
		{Name: "A_SITE", Columns: []string{"SITE", "REGION"}, ReferencedTable: "GEO.SITES", ReferencedColumns: []string{"ID", "REGION_ID"}},
		{Name: "B_TOWN", Columns: []string{"TOWN"}, ReferencedTable: "GEO.TOWNS", ReferencedColumns: []string{"CODE"}},
	}, metadata["foreign_keys"])
	assert.Equal(t, []string{"GEO", "PAYROLL", "TAXES"}, d.asked, "each schema is read once")
	assert.Equal(t, 1, strings.Count(logged, `"level":"warn"`))
	assert.Empty(t, run.lineage)
	assert.Len(t, run.assets, 1)
}
