package spanner

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Dialects, as the database admin API names them.
const (
	dialectGoogleSQL  = "GOOGLE_STANDARD_SQL"
	dialectPostgreSQL = "POSTGRESQL"
)

// The catalog is read with SELECT * from INFORMATION_SCHEMA views, which both dialects expose under the same view and column names apart from case, so one set of statements serves both. Columns are picked by name in Go, so a column an older Spanner or the emulator lacks reads as empty rather than failing the statement, and system schemas are filtered here because GoogleSQL stores their names in upper case and PostgreSQL in lower case.

// systemSchemas are Spanner's own schemas, compared in upper case.
var systemSchemas = map[string]bool{"INFORMATION_SCHEMA": true, "SPANNER_SYS": true, "PG_CATALOG": true}

// schemaOf normalises a schema name: the default schema, "" in GoogleSQL and public in PostgreSQL, becomes "".
func schemaOf(dialect, schema string) string {
	if dialect == dialectPostgreSQL && schema == "public" {
		return ""
	}
	return schema
}

// qualified is an object's name with its schema, as SQL in its database refers to it.
func qualified(schema, name string) string {
	if schema == "" {
		return name
	}
	return schema + "." + name
}

// dbSchema is what INFORMATION_SCHEMA says about one database.
type dbSchema struct {
	dialect       string
	options       map[string]string
	tables        []*table
	changeStreams []*changeStream
	sequences     []*sequence
}

type table struct {
	schema, name   string
	view           bool
	parent         string // qualified name of the interleave parent
	parentSchema   string
	parentName     string
	interleaveType string
	onDelete       string
	rowDeletion    string
	columns        []tableColumn
	primaryKey     []string
	indexes        []index
	foreignKeys    []foreignKey
	definition     string
	securityType   string
}

type tableColumn struct {
	name, dataType, defaultValue, generation string
	nullable                                 bool
}

type index struct {
	Name          string   `json:"name"`
	Type          string   `json:"type,omitempty"`
	Columns       []string `json:"columns"`
	Storing       []string `json:"storing,omitempty"`
	Unique        bool     `json:"unique"`
	NullFiltered  bool     `json:"null_filtered"`
	InterleavedIn string   `json:"interleaved_in,omitempty"`
	Filter        string   `json:"filter,omitempty"`
}

type foreignKey struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns,omitempty"`
	OnDelete          string   `json:"on_delete,omitempty"`
	Enforced          bool     `json:"enforced"`

	refSchema, refName string
}

type changeStream struct {
	schema, name string
	all          bool
	tables       []watchedTable
	options      map[string]string
}

type watchedTable struct {
	schema, name string
	allColumns   bool
	columns      []string
}

type sequence struct {
	schema, name, dataType string
	options                map[string]string
}

// catalogReader reads one database's INFORMATION_SCHEMA.
type catalogReader struct {
	b                  backend
	instance, database string
	dialect            string
}

func (c *catalogReader) read(ctx context.Context, view string) ([]record, error) {
	rows, err := c.b.Query(ctx, c.instance, c.database, "SELECT * FROM information_schema."+view)
	if err != nil {
		return nil, fmt.Errorf("reading information_schema.%s of %s/%s: %w", view, c.instance, c.database, err)
	}
	// Leave out Spanner's own schemas, whichever column names the schema in this view.
	out := rows[:0]
	for _, r := range rows {
		schema := firstOf(r, "table_schema", "constraint_schema", "change_stream_schema", "sequence_schema", "schema", "schema_name")
		if systemSchemas[strings.ToUpper(schema)] {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func firstOf(r record, keys ...string) string {
	for _, k := range keys {
		if v, ok := r[k]; ok {
			return v
		}
	}
	return ""
}

// readSchema reads everything discovery needs about one database. Any statement failing fails the whole read, so a database is never sent with half its schema.
func readSchema(ctx context.Context, b backend, config *Config, instance, database, dialect string) (*dbSchema, error) {
	c := &catalogReader{b: b, instance: instance, database: database, dialect: dialect}
	s := &dbSchema{dialect: dialect, options: map[string]string{}}
	norm := func(schema string) string { return schemaOf(dialect, schema) }

	options, err := c.read(ctx, "database_options")
	if err != nil {
		return nil, err
	}
	for _, r := range options {
		s.options[r.str("option_name")] = r.str("option_value")
	}

	tableRows, err := c.read(ctx, "tables")
	if err != nil {
		return nil, err
	}
	byKey := map[string]*table{}
	for _, r := range tableRows {
		kind := strings.ToUpper(r.str("table_type"))
		if kind != "BASE TABLE" && kind != "VIEW" {
			continue
		}
		if kind == "VIEW" && !config.IncludeViews {
			continue
		}
		t := &table{
			schema:      norm(r.str("table_schema")),
			name:        r.str("table_name"),
			view:        kind == "VIEW",
			rowDeletion: r.str("row_deletion_policy_expression"),
		}
		if parent := r.str("parent_table_name"); parent != "" {
			t.parentSchema, t.parentName = t.schema, parent
			if i := strings.LastIndex(parent, "."); i >= 0 {
				t.parentSchema, t.parentName = norm(parent[:i]), parent[i+1:]
			}
			t.parent = qualified(t.parentSchema, t.parentName)
			t.interleaveType = r.str("interleave_type")
			if t.interleaveType == "" {
				t.interleaveType = "IN PARENT"
			}
			t.onDelete = r.str("on_delete_action")
		}
		byKey[qualified(t.schema, t.name)] = t
		s.tables = append(s.tables, t)
	}
	sort.Slice(s.tables, func(i, j int) bool {
		return qualified(s.tables[i].schema, s.tables[i].name) < qualified(s.tables[j].schema, s.tables[j].name)
	})
	lookup := func(schema, name string) *table { return byKey[qualified(norm(schema), name)] }

	columnRows, err := c.read(ctx, "columns")
	if err != nil {
		return nil, err
	}
	sort.SliceStable(columnRows, func(i, j int) bool {
		return atoi(columnRows[i].str("ordinal_position")) < atoi(columnRows[j].str("ordinal_position"))
	})
	for _, r := range columnRows {
		t := lookup(r.str("table_schema"), r.str("table_name"))
		if t == nil {
			continue
		}
		dataType := r.str("spanner_type")
		if dataType == "" {
			dataType = r.str("data_type")
		}
		t.columns = append(t.columns, tableColumn{
			name:         r.str("column_name"),
			dataType:     dataType,
			nullable:     strings.EqualFold(r.str("is_nullable"), "YES"),
			defaultValue: r.str("column_default"),
			generation:   r.str("generation_expression"),
		})
	}

	if err := readIndexes(ctx, c, s, lookup); err != nil {
		return nil, err
	}
	if err := readForeignKeys(ctx, c, s, lookup, norm); err != nil {
		return nil, err
	}

	if config.IncludeViews {
		views, err := c.read(ctx, "views")
		if err != nil {
			return nil, err
		}
		for _, r := range views {
			if t := lookup(r.str("table_schema"), r.str("table_name")); t != nil {
				t.definition = r.str("view_definition")
				t.securityType = r.str("security_type")
			}
		}
	}

	if config.IncludeChangeStreams {
		if err := readChangeStreams(ctx, c, s, norm); err != nil {
			return nil, err
		}
	}
	if config.IncludeSequences {
		if err := readSequences(ctx, c, s, norm); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// indexColumnRows is the index_columns view, split by index.
type indexKey struct{ schema, table, index string }

func readIndexes(ctx context.Context, c *catalogReader, s *dbSchema, lookup func(schema, name string) *table) error {
	columnRows, err := c.read(ctx, "index_columns")
	if err != nil {
		return err
	}
	keyCols := map[indexKey][]record{}
	for _, r := range columnRows {
		k := indexKey{schemaOf(s.dialect, r.str("table_schema")), r.str("table_name"), r.str("index_name")}
		keyCols[k] = append(keyCols[k], r)
	}
	for k := range keyCols {
		rows := keyCols[k]
		sort.SliceStable(rows, func(i, j int) bool {
			return atoi(rows[i].str("ordinal_position")) < atoi(rows[j].str("ordinal_position"))
		})
	}

	// Primary keys come from the PRIMARY_KEY index of each table.
	for _, t := range s.tables {
		for _, r := range keyCols[indexKey{t.schema, t.name, "PRIMARY_KEY"}] {
			if r.str("ordinal_position") != "" {
				t.primaryKey = append(t.primaryKey, r.str("column_name"))
			}
		}
	}

	indexRows, err := c.read(ctx, "indexes")
	if err != nil {
		return err
	}
	sort.Slice(indexRows, func(i, j int) bool { return indexRows[i].str("index_name") < indexRows[j].str("index_name") })
	for _, r := range indexRows {
		kind := strings.ToUpper(r.str("index_type"))
		// Spanner manages the indexes that back foreign keys itself, under generated names.
		if kind == "PRIMARY_KEY" || r.yes("spanner_is_managed") {
			continue
		}
		t := lookup(r.str("table_schema"), r.str("table_name"))
		if t == nil {
			continue
		}
		ix := index{
			Name:          r.str("index_name"),
			Unique:        r.yes("is_unique"),
			NullFiltered:  r.yes("is_null_filtered"),
			InterleavedIn: r.str("parent_table_name"),
			Filter:        r.str("filter"),
			Columns:       []string{},
		}
		if kind != "INDEX" {
			ix.Type = kind
		}
		for _, cr := range keyCols[indexKey{t.schema, t.name, ix.Name}] {
			name := cr.str("column_name")
			if cr.str("ordinal_position") == "" {
				ix.Storing = append(ix.Storing, name)
				continue
			}
			if ordering := strings.ToUpper(cr.str("column_ordering")); ordering != "" && ordering != "ASC" {
				name += " " + ordering
			}
			ix.Columns = append(ix.Columns, name)
		}
		sort.Strings(ix.Storing)
		t.indexes = append(t.indexes, ix)
	}
	return nil
}

type constraintKey struct{ schema, name string }

func readForeignKeys(ctx context.Context, c *catalogReader, s *dbSchema, lookup func(schema, name string) *table, norm func(string) string) error {
	constraints, err := c.read(ctx, "table_constraints")
	if err != nil {
		return err
	}
	referential, err := c.read(ctx, "referential_constraints")
	if err != nil {
		return err
	}
	usage, err := c.read(ctx, "constraint_table_usage")
	if err != nil {
		return err
	}
	keyUsage, err := c.read(ctx, "key_column_usage")
	if err != nil {
		return err
	}
	indexColumns, err := c.read(ctx, "index_columns")
	if err != nil {
		return err
	}

	ref := map[constraintKey]record{}
	for _, r := range referential {
		ref[constraintKey{norm(r.str("constraint_schema")), r.str("constraint_name")}] = r
	}
	// For a foreign key, constraint_table_usage names the table it references.
	usedTable := map[constraintKey][]record{}
	for _, r := range usage {
		k := constraintKey{norm(r.str("constraint_schema")), r.str("constraint_name")}
		usedTable[k] = append(usedTable[k], r)
	}
	keyCols := map[constraintKey][]record{}
	for _, r := range keyUsage {
		k := constraintKey{norm(r.str("constraint_schema")), r.str("constraint_name")}
		keyCols[k] = append(keyCols[k], r)
	}
	for k := range keyCols {
		rows := keyCols[k]
		sort.SliceStable(rows, func(i, j int) bool {
			return atoi(rows[i].str("ordinal_position")) < atoi(rows[j].str("ordinal_position"))
		})
	}
	ixCols := map[indexKey][]record{}
	for _, r := range indexColumns {
		if r.str("ordinal_position") == "" {
			continue
		}
		k := indexKey{norm(r.str("table_schema")), r.str("table_name"), r.str("index_name")}
		ixCols[k] = append(ixCols[k], r)
	}
	for k := range ixCols {
		rows := ixCols[k]
		sort.SliceStable(rows, func(i, j int) bool {
			return atoi(rows[i].str("ordinal_position")) < atoi(rows[j].str("ordinal_position"))
		})
	}

	sort.Slice(constraints, func(i, j int) bool {
		return constraints[i].str("constraint_name") < constraints[j].str("constraint_name")
	})
	for _, r := range constraints {
		if !strings.EqualFold(r.str("constraint_type"), "FOREIGN KEY") {
			continue
		}
		t := lookup(r.str("table_schema"), r.str("table_name"))
		if t == nil {
			continue
		}
		k := constraintKey{norm(r.str("constraint_schema")), r.str("constraint_name")}
		fk := foreignKey{Name: k.name, Columns: []string{}, Enforced: !strings.EqualFold(r.str("enforced"), "NO")}
		for _, u := range usedTable[k] {
			fk.refSchema, fk.refName = norm(u.str("table_schema")), u.str("table_name")
		}
		if fk.refName == "" {
			return fmt.Errorf("reading foreign key %s of %s/%s: the referenced table is not visible", k.name, c.instance, c.database)
		}
		fk.ReferencedTable = qualified(fk.refSchema, fk.refName)

		// The referenced columns are those of the unique constraint or index the key points at, in the order the key's positions give.
		var unique []string
		if rr, ok := ref[k]; ok {
			fk.OnDelete = rr.str("delete_rule")
			uk := constraintKey{norm(rr.str("unique_constraint_schema")), rr.str("unique_constraint_name")}
			for _, kc := range keyCols[uk] {
				unique = append(unique, kc.str("column_name"))
			}
			if len(unique) == 0 {
				for _, ic := range ixCols[indexKey{fk.refSchema, fk.refName, uk.name}] {
					unique = append(unique, ic.str("column_name"))
				}
			}
		}
		for _, kc := range keyCols[k] {
			fk.Columns = append(fk.Columns, kc.str("column_name"))
			if pos := atoi(kc.str("position_in_unique_constraint")); pos >= 1 && pos <= len(unique) {
				fk.ReferencedColumns = append(fk.ReferencedColumns, unique[pos-1])
			}
		}
		if len(fk.ReferencedColumns) != len(fk.Columns) {
			fk.ReferencedColumns = nil
		}
		t.foreignKeys = append(t.foreignKeys, fk)
	}
	return nil
}

func readChangeStreams(ctx context.Context, c *catalogReader, s *dbSchema, norm func(string) string) error {
	streams, err := c.read(ctx, "change_streams")
	if err != nil {
		return err
	}
	tables, err := c.read(ctx, "change_stream_tables")
	if err != nil {
		return err
	}
	columns, err := c.read(ctx, "change_stream_columns")
	if err != nil {
		return err
	}
	options, err := c.read(ctx, "change_stream_options")
	if err != nil {
		return err
	}
	key := func(r record) string {
		return qualified(norm(r.str("change_stream_schema")), r.str("change_stream_name"))
	}
	byKey := map[string]*changeStream{}
	for _, r := range streams {
		cs := &changeStream{schema: norm(r.str("change_stream_schema")), name: r.str("change_stream_name"), all: r.yes("all"), options: map[string]string{}}
		byKey[key(r)] = cs
		s.changeStreams = append(s.changeStreams, cs)
	}
	sort.Slice(s.changeStreams, func(i, j int) bool {
		return qualified(s.changeStreams[i].schema, s.changeStreams[i].name) < qualified(s.changeStreams[j].schema, s.changeStreams[j].name)
	})
	for _, r := range options {
		if cs := byKey[key(r)]; cs != nil {
			cs.options[r.str("option_name")] = r.str("option_value")
		}
	}
	watched := map[string]map[string]*watchedTable{}
	for _, r := range tables {
		cs := byKey[key(r)]
		if cs == nil {
			continue
		}
		wt := watchedTable{schema: norm(r.str("table_schema")), name: r.str("table_name"), allColumns: r.yes("all_columns")}
		cs.tables = append(cs.tables, wt)
	}
	for _, cs := range s.changeStreams {
		sort.Slice(cs.tables, func(i, j int) bool {
			return qualified(cs.tables[i].schema, cs.tables[i].name) < qualified(cs.tables[j].schema, cs.tables[j].name)
		})
		m := map[string]*watchedTable{}
		for i := range cs.tables {
			m[qualified(cs.tables[i].schema, cs.tables[i].name)] = &cs.tables[i]
		}
		watched[qualified(cs.schema, cs.name)] = m
	}
	for _, r := range columns {
		wt := watched[key(r)][qualified(norm(r.str("table_schema")), r.str("table_name"))]
		if wt != nil {
			wt.columns = append(wt.columns, r.str("column_name"))
		}
	}
	for _, cs := range s.changeStreams {
		for i := range cs.tables {
			sort.Strings(cs.tables[i].columns)
		}
	}
	return nil
}

func readSequences(ctx context.Context, c *catalogReader, s *dbSchema, norm func(string) string) error {
	rows, err := c.read(ctx, "sequences")
	if err != nil {
		return err
	}
	byKey := map[string]*sequence{}
	for _, r := range rows {
		seq := &sequence{
			schema:   norm(firstOf(r, "sequence_schema", "schema")),
			name:     firstOf(r, "sequence_name", "name"),
			dataType: r.str("data_type"),
			options:  map[string]string{},
		}
		// PostgreSQL keeps the options as columns of the sequences view.
		for column, option := range map[string]string{
			"sequence_kind": "sequence_kind", "counter_start_value": "start_with_counter",
			"skip_range_min": "skip_range_min", "skip_range_max": "skip_range_max",
		} {
			if v := r.str(column); v != "" {
				seq.options[option] = v
			}
		}
		byKey[qualified(seq.schema, seq.name)] = seq
		s.sequences = append(s.sequences, seq)
	}
	sort.Slice(s.sequences, func(i, j int) bool {
		return qualified(s.sequences[i].schema, s.sequences[i].name) < qualified(s.sequences[j].schema, s.sequences[j].name)
	})
	// GoogleSQL keeps them in a view of their own.
	if c.dialect == dialectGoogleSQL && len(s.sequences) > 0 {
		options, err := c.read(ctx, "sequence_options")
		if err != nil {
			return err
		}
		for _, r := range options {
			if seq := byKey[qualified(norm(r.str("schema")), r.str("name"))]; seq != nil {
				seq.options[r.str("option_name")] = r.str("option_value")
			}
		}
	}
	return nil
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
