package spanner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeDB is one database of the fake: its INFORMATION_SCHEMA views as rows keyed by view name, and what the admin API says about it.
type fakeDB struct {
	info    databaseInfo
	views   map[string][]record
	rows    [][]any
	columns []resultColumn
	plan    []planNode
	ddl     []string
	ops     []operationInfo
	backups []backupInfo
}

// fakeBackend stands in for Spanner. Its views follow the shapes INFORMATION_SCHEMA returns in each dialect: GoogleSQL with upper-case system schema names and BOOL flags, PostgreSQL with lower-case ones and YES or NO.
type fakeBackend struct {
	mu        sync.Mutex
	instances []instanceInfo
	dbs       map[string]map[string]*fakeDB
	failView  string
	queries   []string
	created   []string
	closed    bool
}

func (f *fakeBackend) db(instance, database string) (*fakeDB, error) {
	d, ok := f.dbs[instance][database]
	if !ok {
		return nil, errors.New("database not found")
	}
	return d, nil
}

func (f *fakeBackend) Instances(context.Context) ([]instanceInfo, error) {
	return f.instances, nil
}

func (f *fakeBackend) Databases(_ context.Context, instance string) ([]databaseInfo, error) {
	var out []databaseInfo
	for _, d := range f.dbs[instance] {
		out = append(out, d.info)
	}
	return out, nil
}

func (f *fakeBackend) Query(_ context.Context, instance, database, sql string) ([]record, error) {
	f.mu.Lock()
	f.queries = append(f.queries, sql)
	f.mu.Unlock()
	d, err := f.db(instance, database)
	if err != nil {
		return nil, err
	}
	view := strings.TrimPrefix(sql, "SELECT * FROM information_schema.")
	if view == f.failView {
		return nil, errors.New("permission denied on " + view)
	}
	out := make([]record, len(d.views[view]))
	for i, r := range d.views[view] {
		c := record{}
		for k, v := range r {
			c[k] = v
		}
		out[i] = c
	}
	return out, nil
}

func (f *fakeBackend) Stream(_ context.Context, instance, database, sql string, columns func([]resultColumn) error, row func([]any) (bool, error)) error {
	f.mu.Lock()
	f.queries = append(f.queries, sql)
	f.mu.Unlock()
	d, err := f.db(instance, database)
	if err != nil {
		return err
	}
	if err := columns(d.columns); err != nil {
		return err
	}
	for _, r := range d.rows {
		more, err := row(r)
		if err != nil || !more {
			return err
		}
	}
	return nil
}

func (f *fakeBackend) Plan(_ context.Context, instance, database, _ string) ([]planNode, error) {
	d, err := f.db(instance, database)
	if err != nil {
		return nil, err
	}
	return d.plan, nil
}

func (f *fakeBackend) DDL(_ context.Context, instance, database string) ([]string, error) {
	d, err := f.db(instance, database)
	if err != nil {
		return nil, err
	}
	return d.ddl, nil
}

func (f *fakeBackend) Operations(_ context.Context, instance, database string) ([]operationInfo, error) {
	d, err := f.db(instance, database)
	if err != nil {
		return nil, err
	}
	return d.ops, nil
}

func (f *fakeBackend) Backups(_ context.Context, instance, database string) ([]backupInfo, error) {
	d, err := f.db(instance, database)
	if err != nil {
		return nil, err
	}
	return d.backups, nil
}

func (f *fakeBackend) CreateBackup(_ context.Context, instance, database, backupID string, expire time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, instance+"/"+database+"/"+backupID+"@"+expire.Format(time.RFC3339))
	return "projects/p/instances/" + instance + "/backups/" + backupID + "/operations/op1", nil
}

func (f *fakeBackend) Close() { f.closed = true }

func (f *fakeBackend) source() *Source {
	return &Source{
		connect: func(context.Context, *Config) (backend, error) { return f, nil },
		now:     func() time.Time { return time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) },
	}
}

func rec(kv ...string) record {
	r := record{}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i]] = kv[i+1]
	}
	return r
}

// googleSQLShop is a GoogleSQL database with an interleaved pair, a foreign key, an index and the index Spanner manages for the key, a view, a change stream over every table and a sequence.
func googleSQLShop() *fakeDB {
	return &fakeDB{
		info: databaseInfo{ID: "shop", State: "READY", Dialect: dialectGoogleSQL, VersionRetention: "1h", CreateTime: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)},
		views: map[string][]record{
			"database_options": {rec("schema_name", "", "option_name", "version_retention_period", "option_value", "2d"), rec("schema_name", "", "option_name", "database_dialect", "option_value", dialectGoogleSQL)},
			"tables": {
				rec("table_schema", "", "table_name", "Orders", "parent_table_name", "Customers", "on_delete_action", "CASCADE", "table_type", "BASE TABLE", "interleave_type", "IN PARENT"),
				rec("table_schema", "", "table_name", "Customers", "table_type", "BASE TABLE", "row_deletion_policy_expression", "OLDER_THAN(CreatedAt, INTERVAL 30 DAY)"),
				rec("table_schema", "", "table_name", "Products", "table_type", "BASE TABLE"),
				rec("table_schema", "", "table_name", "BigOrders", "table_type", "VIEW"),
				rec("table_schema", "INFORMATION_SCHEMA", "table_name", "TABLES", "table_type", "VIEW"),
			},
			"columns": {
				rec("table_schema", "", "table_name", "Orders", "column_name", "Total", "ordinal_position", "3", "is_nullable", "YES", "spanner_type", "NUMERIC"),
				rec("table_schema", "", "table_name", "Orders", "column_name", "CustomerId", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "INT64"),
				rec("table_schema", "", "table_name", "Orders", "column_name", "OrderId", "ordinal_position", "2", "is_nullable", "NO", "spanner_type", "INT64"),
				rec("table_schema", "", "table_name", "Orders", "column_name", "ProductId", "ordinal_position", "4", "is_nullable", "YES", "spanner_type", "STRING(36)"),
				rec("table_schema", "", "table_name", "Customers", "column_name", "CustomerId", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "INT64"),
				rec("table_schema", "", "table_name", "Customers", "column_name", "Tier", "ordinal_position", "2", "is_nullable", "YES", "spanner_type", "STRING(10)", "column_default", "'basic'"),
				rec("table_schema", "", "table_name", "Customers", "column_name", "Upper", "ordinal_position", "3", "is_nullable", "YES", "spanner_type", "STRING(10)", "generation_expression", "UPPER(Tier)"),
				rec("table_schema", "", "table_name", "Products", "column_name", "ProductId", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "STRING(36)"),
				rec("table_schema", "", "table_name", "BigOrders", "column_name", "OrderId", "ordinal_position", "1", "is_nullable", "YES", "spanner_type", "INT64"),
				rec("table_schema", "INFORMATION_SCHEMA", "table_name", "TABLES", "column_name", "TABLE_NAME", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "STRING(MAX)"),
			},
			"index_columns": {
				rec("table_schema", "", "table_name", "Orders", "index_name", "PRIMARY_KEY", "column_name", "OrderId", "ordinal_position", "2"),
				rec("table_schema", "", "table_name", "Orders", "index_name", "PRIMARY_KEY", "column_name", "CustomerId", "ordinal_position", "1"),
				rec("table_schema", "", "table_name", "Customers", "index_name", "PRIMARY_KEY", "column_name", "CustomerId", "ordinal_position", "1"),
				rec("table_schema", "", "table_name", "Products", "index_name", "PRIMARY_KEY", "column_name", "ProductId", "ordinal_position", "1"),
				rec("table_schema", "", "table_name", "Orders", "index_name", "OrdersByTotal", "column_name", "Total", "ordinal_position", "1", "column_ordering", "DESC"),
				rec("table_schema", "", "table_name", "Orders", "index_name", "OrdersByTotal", "column_name", "ProductId", "ordinal_position", ""),
				rec("table_schema", "", "table_name", "Orders", "index_name", "IDX_Orders_ProductId_N_1", "column_name", "ProductId", "ordinal_position", "1", "column_ordering", "ASC"),
			},
			"indexes": {
				rec("table_schema", "", "table_name", "Orders", "index_name", "PRIMARY_KEY", "index_type", "PRIMARY_KEY", "is_unique", "true"),
				rec("table_schema", "", "table_name", "Orders", "index_name", "OrdersByTotal", "index_type", "INDEX", "is_unique", "false", "is_null_filtered", "false", "parent_table_name", "Customers", "spanner_is_managed", "false"),
				rec("table_schema", "", "table_name", "Orders", "index_name", "IDX_Orders_ProductId_N_1", "index_type", "INDEX", "spanner_is_managed", "true"),
			},
			"table_constraints": {
				rec("constraint_schema", "", "constraint_name", "PK_Products", "table_schema", "", "table_name", "Products", "constraint_type", "PRIMARY KEY", "enforced", "YES"),
				rec("constraint_schema", "", "constraint_name", "FK_OrderProduct", "table_schema", "", "table_name", "Orders", "constraint_type", "FOREIGN KEY", "enforced", "YES"),
			},
			"referential_constraints": {
				rec("constraint_schema", "", "constraint_name", "FK_OrderProduct", "unique_constraint_schema", "", "unique_constraint_name", "PK_Products", "delete_rule", "NO ACTION"),
			},
			"constraint_table_usage": {
				rec("table_schema", "", "table_name", "Products", "constraint_schema", "", "constraint_name", "FK_OrderProduct"),
				rec("table_schema", "", "table_name", "Products", "constraint_schema", "", "constraint_name", "PK_Products"),
			},
			"key_column_usage": {
				rec("constraint_schema", "", "constraint_name", "FK_OrderProduct", "table_schema", "", "table_name", "Orders", "column_name", "ProductId", "ordinal_position", "1", "position_in_unique_constraint", "1"),
				rec("constraint_schema", "", "constraint_name", "PK_Products", "table_schema", "", "table_name", "Products", "column_name", "ProductId", "ordinal_position", "1"),
			},
			"views": {
				rec("table_schema", "", "table_name", "BigOrders", "view_definition", "SELECT OrderId FROM Orders WHERE Total > 100", "security_type", "INVOKER"),
			},
			"change_streams": {
				rec("change_stream_schema", "", "change_stream_name", "Everything", "all", "true"),
			},
			"change_stream_options": {
				rec("change_stream_schema", "", "change_stream_name", "Everything", "option_name", "retention_period", "option_value", "36h"),
			},
			"sequences": {
				rec("schema", "", "name", "TicketSeq", "data_type", "INT64"),
			},
			"sequence_options": {
				rec("schema", "", "name", "TicketSeq", "option_name", "sequence_kind", "option_value", "bit_reversed_positive"),
			},
		},
		ddl:  []string{"CREATE TABLE Customers (CustomerId INT64 NOT NULL) PRIMARY KEY (CustomerId)"},
		plan: []planNode{{DisplayName: "Distributed Union"}, {DisplayName: "Scan", Metadata: map[string]string{"scan_type": "TableScan", "scan_target": "Customers"}}, {DisplayName: "Scan", Metadata: map[string]string{"scan_type": "IndexScan", "scan_target": "OrdersByTotal"}}},
	}
}

// postgresLedger is a PostgreSQL-dialect database: public is the default schema and flags are YES or NO.
func postgresLedger() *fakeDB {
	return &fakeDB{
		info: databaseInfo{ID: "ledger", State: "READY", Dialect: dialectPostgreSQL},
		views: map[string][]record{
			"database_options": {rec("schema_name", "public", "option_name", "database_dialect", "option_value", dialectPostgreSQL)},
			"tables": {
				rec("table_schema", "public", "table_name", "accounts", "table_type", "BASE TABLE"),
				rec("table_schema", "public", "table_name", "invoices", "table_type", "BASE TABLE", "parent_table_name", "accounts", "on_delete_action", "CASCADE", "interleave_type", "IN PARENT"),
				rec("table_schema", "billing", "table_name", "entries", "table_type", "BASE TABLE"),
				rec("table_schema", "pg_catalog", "table_name", "pg_class", "table_type", "VIEW"),
			},
			"columns": {
				rec("table_schema", "public", "table_name", "accounts", "column_name", "account_id", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "bigint"),
				rec("table_schema", "public", "table_name", "invoices", "column_name", "account_id", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "bigint"),
				rec("table_schema", "billing", "table_name", "entries", "column_name", "entry_id", "ordinal_position", "1", "is_nullable", "NO", "spanner_type", "bigint"),
			},
			"index_columns": {
				rec("table_schema", "public", "table_name", "accounts", "index_name", "PRIMARY_KEY", "column_name", "account_id", "ordinal_position", "1"),
				rec("table_schema", "billing", "table_name", "entries", "index_name", "PRIMARY_KEY", "column_name", "entry_id", "ordinal_position", "1"),
				rec("table_schema", "public", "table_name", "invoices", "index_name", "invoices_by_account", "column_name", "account_id", "ordinal_position", "1", "column_ordering", "ASC"),
			},
			"indexes": {
				rec("table_schema", "public", "table_name", "invoices", "index_name", "invoices_by_account", "index_type", "INDEX", "is_unique", "YES", "is_null_filtered", "NO", "spanner_is_managed", "NO"),
			},
			"change_streams": {
				rec("change_stream_schema", "billing", "change_stream_name", "entries_stream", "all", "NO"),
			},
			"change_stream_tables": {
				rec("change_stream_schema", "billing", "change_stream_name", "entries_stream", "table_schema", "billing", "table_name", "entries", "all_columns", "YES"),
			},
			"sequences": {
				rec("sequence_schema", "public", "sequence_name", "ticket_seq", "data_type", "INT64", "sequence_kind", "bit_reversed_positive"),
			},
		},
	}
}

func newFake() *fakeBackend {
	return &fakeBackend{
		instances: []instanceInfo{{ID: "orders", DisplayName: "Orders", Config: "regional-europe-west1", NodeCount: 1, ProcessingUnits: 1000, State: "READY", Edition: "STANDARD"}},
		dbs:       map[string]map[string]*fakeDB{"orders": {"shop": googleSQLShop(), "ledger": postgresLedger()}},
	}
}

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"project_id": "acme", "query_instance": "orders", "query_database": "shop"}
}
