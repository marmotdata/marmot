package starrocks

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shopServer answers the queries of discovery for a table, a view and a materialized view, and fails the ones that contain fail.
type shopServer struct{ fail string }

func (s shopServer) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s shopServer) Driver() driver.Driver                        { return nil }
func (s shopServer) Prepare(string) (driver.Stmt, error)          { return nil, errors.ErrUnsupported }
func (s shopServer) Close() error                                 { return nil }
func (s shopServer) Begin() (driver.Tx, error)                    { return nil, errors.ErrUnsupported }
func (s shopServer) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if s.fail != "" && strings.Contains(query, s.fail) {
		return nil, errors.New("the frontend is busy")
	}
	table := func(name, tableType, engine string) []driver.Value {
		return []driver.Value{name, tableType, engine, "", nil, nil, nil, nil}
	}
	switch {
	case strings.Contains(query, "information_schema.tables"):
		return &shopRows{8, [][]driver.Value{table("orders", "BASE TABLE", "StarRocks"), table("recent", "VIEW", ""), table("totals", "VIEW", "StarRocks")}}, nil
	case strings.Contains(query, "SHOW CREATE TABLE"):
		return &shopRows{2, [][]driver.Value{{"orders", "CREATE TABLE `orders` (`id` int) ENGINE=OLAP"}}}, nil
	case strings.Contains(query, "SHOW CREATE"):
		return &shopRows{2, [][]driver.Value{{"view", "CREATE VIEW `v` AS SELECT `id` FROM `shop`.`orders`"}}}, nil
	}
	return &shopRows{9, nil}, nil
}

type shopRows struct {
	columns int
	rows    [][]driver.Value
}

func (r *shopRows) Columns() []string { return make([]string, r.columns) }
func (r *shopRows) Close() error      { return nil }
func (r *shopRows) Next(into []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(into, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func TestDiscoverDatabase_NamesWhatItCouldNotRead(t *testing.T) {
	config := &Config{Host: "localhost", Catalog: defaultCatalog, IncludeViews: true, IncludeMaterializedViews: true}
	database, orders := assetMRN(config, "Database", "shop"), assetMRN(config, "Table", "shop", "orders")
	recent, totals := assetMRN(config, "View", "shop", "recent"), assetMRN(config, "View", "shop", "totals")
	for fail, want := range map[string][]string{
		"":                                      nil,
		"information_schema.tables":             {database},
		"SHOW CREATE TABLE":                     {orders},
		"SHOW CREATE VIEW":                      {recent},
		"information_schema.materialized_views": {recent, totals},
		"key_column_usage":                      {orders},
	} {
		t.Run(fail, func(t *testing.T) {
			db := sql.OpenDB(shopServer{fail})
			defer func() { _ = db.Close() }()
			conn, err := db.Conn(t.Context())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			d := newDiscovery()
			(&Source{config: config, conn: conn}).discoverDatabase(t.Context(), d, "shop", "", "")
			var unread []string
			for _, part := range d.notRead {
				assert.Empty(t, part.Type)
				assert.Contains(t, part.Reason, "shop")
				unread = append(unread, part.Under)
			}
			assert.Equal(t, want, unread)
		})
	}
}
