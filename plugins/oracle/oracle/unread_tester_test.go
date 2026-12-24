package oracle

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fromView = regexp.MustCompile(`FROM ALL_([A-Z_]+)`)

// office answers the dictionary views by name. broken names one that fails, after the given number of rows.
type office struct {
	rows   map[string][][]driver.Value
	broken string
	after  int
}

func (o *office) Connect(context.Context) (driver.Conn, error) { return officeConn{o}, nil }
func (o *office) Driver() driver.Driver                        { return nil }

type officeConn struct{ o *office }

func (officeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (officeConn) Close() error                        { return nil }
func (officeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c officeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	m := fromView.FindStringSubmatch(query)
	if m == nil {
		return nil, errors.New("ORA-00942: table or view does not exist")
	}
	r := &officeRows{columns: strings.Count(query[:strings.Index(query, "FROM")], ",") + 1, rows: c.o.rows[m[1]]}
	if m[1] == c.o.broken {
		if c.o.after == 0 {
			return nil, errors.New("ORA-01031: insufficient privileges")
		}
		r.rows, r.fail = r.rows[:min(c.o.after, len(r.rows))], errors.New("ORA-03113: end-of-file on communication channel")
	}
	return r, nil
}

type officeRows struct {
	columns int
	rows    [][]driver.Value
	fail    error
}

func (r *officeRows) Columns() []string { return make([]string, r.columns) }
func (r *officeRows) Close() error      { return nil }
func (r *officeRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		if r.fail != nil {
			return r.fail
		}
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func hr() *office {
	table := func(n string) []driver.Value {
		return []driver.Value{"HR", n, "USERS", int64(3), nil, nil, "NO", "N", nil, nil}
	}
	proc := func(n string) []driver.Value { return []driver.Value{"HR", n, "PROCEDURE", "VALID", nil, nil} }
	return &office{rows: map[string][][]driver.Value{
		"TABLES":  {table("EMPLOYEES"), table("PAY"), table("MV_SALES")},
		"VIEWS":   {{"HR", "V_ONE", int64(5), "SELECT 1 FROM dual", nil}, {"HR", "V_TWO", int64(5), "SELECT 1 FROM dual", nil}},
		"MVIEWS":  {{"HR", "MV_SALES", "SELECT 1 FROM dual", nil, nil, nil, nil, nil}},
		"OBJECTS": {proc("P_ONE"), proc("P_TWO")},
	}}
}

// read runs a schema the way Discover does.
func (o *office) read(t *testing.T) map[string]string {
	t.Helper()
	db := sql.OpenDB(o)
	t.Cleanup(func() { _ = db.Close() })
	config := &Config{IncludeViews: true, IncludeMaterializedViews: true, IncludeProcedures: true, IncludeColumns: true, DiscoverForeignKeys: true}
	config.Host, config.ServiceName = "db", "XE"
	d := &discovery{source: &Source{config: config, db: db}, objects: map[objectRef]string{}, edges: map[string]struct{}{}}
	if err := d.discoverSchema(t.Context(), schemaRow{Name: "HR"}); err != nil {
		d.notRead = append(d.notRead, notListed(d.schemaMRN("HR"), "Database", "tables of some schemas"))
	}
	out := map[string]string{}
	for _, a := range d.assets {
		out[*a.Name] = a.Type
	}
	for _, n := range d.notRead {
		assert.Equal(t, d.schemaMRN("HR"), n.Under)
		out["unread "+n.Type] = n.Reason
	}
	return out
}

func TestTester_AnUnreadKindIsNamed(t *testing.T) {
	whole := hr().read(t)
	require.Len(t, whole, 8, "%v", whole)
	require.Equal(t, "View", whole["MV_SALES"])
	for view, kinds := range map[string][]string{"TABLES": {"Database"}, "MVIEWS": {"Database"}, "VIEWS": {"View", "Database"}, "OBJECTS": {"Function", "Database"}} {
		for _, after := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s_after_%d", view, after), func(t *testing.T) {
				o := hr()
				o.broken, o.after = view, after
				got, named := o.read(t), 0
				for _, k := range kinds {
					if got["unread "+k] != "" {
						named++
					}
				}
				assert.Equal(t, 1, named, "%v", got)
				if got["HR"] == "" {
					assert.Contains(t, got, "unread Database")
				}
				if view != "MVIEWS" && view != "TABLES" {
					assert.Equal(t, "View", got["MV_SALES"])
				}
			})
		}
	}
}

// A row the driver can't decode is skipped with a line in the log only.
func TestTester_ARowThatCannotBeDecodedIsNamed(t *testing.T) {
	for view, name := range map[string]string{"TABLES": "PAY", "VIEWS": "V_TWO", "OBJECTS": "P_TWO"} {
		t.Run(view, func(t *testing.T) {
			o := hr()
			bad := map[string]int{"TABLES": 3, "VIEWS": 2, "OBJECTS": 4}[view]
			o.rows[view][1][bad] = struct{ x int }{}
			got := o.read(t)
			named := false
			for k := range got {
				named = named || strings.HasPrefix(k, "unread")
			}
			assert.True(t, got[name] != "" || named, "%s is gone and nothing is named: %v", name, got)
		})
	}
}

var _ = pluginsdk.NotRead{}
