package mssql

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The schema_changed trigger polls the catalog of the schemas it watches and reports each table whose columns, column types or constraints changed between two polls. It only ever reads, and needs no DDL trigger, which takes permissions a catalog login should not hold. The first poll records where the watch starts and reports nothing.

const (
	triggerSchemaChanged = "schema_changed"

	conditionCreated = "table_created"
	conditionDropped = "table_dropped"
	conditionAltered = "table_altered"

	defaultSchemaPollMinutes = 5
	maxSchemaPollMinutes     = 1440
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerSchemaChanged,
		Version:     1,
		Title:       "Table schema changed",
		Description: "Polls the catalog of the watched schemas and fires once for each table or view that was created or dropped, or whose columns, column types, nullability or constraints changed since the previous poll, with how many columns and constraints were added, dropped and altered. The first poll only records the starting point.",
		Targets:     []pluginsdk.TargetKind{kindTable},
		Conditions:  []string{conditionCreated, conditionDropped, conditionAltered},
		Params: []pluginsdk.ToolParam{
			{Name: "schemas", Description: "Schemas to watch, each as database.schema, such as shop.dbo", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 1025, Pattern: `[^.]+\.[^.]+`},
			{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxSchemaPollMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// tableKey names one table or view in a watched schema.
type tableKey struct{ database, schema, table string }

// tableShape is what the trigger compares between polls: the relation's kind, each column's type and nullability, and each constraint's definition, by name.
type tableShape struct {
	kind        string
	columns     map[string]string
	constraints map[string]string
}

// digest fingerprints a shape, so an event names the exact change it reports.
func (t tableShape) digest() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s;", t.kind)
	for _, m := range []map[string]string{t.columns, t.constraints} {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(h, "%d:%s=%d:%s;", len(k), k, len(m[k]), m[k])
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// shapeReader reads the shapes of every table in some schemas of one database, so a fake can stand in for SQL Server in tests.
type shapeReader interface {
	shapes(ctx context.Context, database string, schemas []string) (map[tableKey]tableShape, error)
}

type connShapeReader struct{ cfg *Config }

// Shapes come from the sys catalog views, which list every object the login can see the definition of, rather than INFORMATION_SCHEMA, which leaves out objects the login holds no permission on, so a changed grant would read as dropped tables. A table with no visible columns still appears, through the outer join. The catalog's text columns do not all share one collation, so each piece of a constraint's definition is cast to the database's before they are joined. The watched schemas travel as one JSON array parameter, which OPENJSON unpacks, so no name is ever written into a statement.
const (
	shapeColumnsQuery = `
		SELECT s.name, o.name, RTRIM(o.type), c.name, TYPE_NAME(c.user_type_id), c.max_length, c.precision, c.scale, c.is_nullable
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		LEFT JOIN sys.columns c ON c.object_id = o.object_id
		WHERE o.type IN ('U', 'V') AND o.is_ms_shipped = 0
		  AND s.name IN (SELECT value FROM OPENJSON(@p1))`
	shapeConstraintsQuery = `
		SELECT s.name, o.name, k.name, CAST(RTRIM(k.type) AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT + N' ' + COALESCE(
		         CAST(cc.definition AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT,
		         CAST(dc.definition + N' ON ' + COL_NAME(dc.parent_object_id, dc.parent_column_id) AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT,
		         (SELECT STRING_AGG(CAST(c.name AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT, N',') WITHIN GROUP (ORDER BY ic.key_ordinal)
		            FROM sys.index_columns ic JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
		           WHERE ic.object_id = kc.parent_object_id AND ic.index_id = kc.unique_index_id AND ic.is_included_column = 0),
		         (SELECT STRING_AGG(CAST(COL_NAME(fkc.parent_object_id, fkc.parent_column_id) + N'>' + COL_NAME(fkc.referenced_object_id, fkc.referenced_column_id) AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT, N',')
		                 WITHIN GROUP (ORDER BY fkc.constraint_column_id)
		            FROM sys.foreign_key_columns fkc WHERE fkc.constraint_object_id = k.object_id)
		           + N' ' + CAST(OBJECT_SCHEMA_NAME(fk.referenced_object_id) + N'.' + OBJECT_NAME(fk.referenced_object_id) AS NVARCHAR(MAX)) COLLATE DATABASE_DEFAULT,
		         N'')
		FROM sys.objects k
		JOIN sys.objects o ON o.object_id = k.parent_object_id
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		LEFT JOIN sys.check_constraints cc ON cc.object_id = k.object_id
		LEFT JOIN sys.default_constraints dc ON dc.object_id = k.object_id
		LEFT JOIN sys.key_constraints kc ON kc.object_id = k.object_id
		LEFT JOIN sys.foreign_keys fk ON fk.object_id = k.object_id
		WHERE k.type IN ('PK', 'UQ', 'F', 'C', 'D') AND o.is_ms_shipped = 0
		  AND s.name IN (SELECT value FROM OPENJSON(@p1))`
)

func (r connShapeReader) shapes(ctx context.Context, database string, schemas []string) (map[tableKey]tableShape, error) {
	schemaList, err := json.Marshal(schemas)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	db, err := openDBAs(ctx, r.cfg, database, "marmot trigger:"+triggerSchemaChanged)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	out := map[tableKey]tableShape{}
	rows, err := db.QueryContext(ctx, shapeColumnsQuery, string(schemaList))
	if err != nil {
		return nil, fmt.Errorf("reading the columns of database %s: %w", database, err)
	}
	for rows.Next() {
		var schema, table, kind string
		var column, typeName sql.NullString
		var maxLength sql.NullInt64
		var precision, scale sql.NullInt32
		var nullable sql.NullBool
		if err := rows.Scan(&schema, &table, &kind, &column, &typeName, &maxLength, &precision, &scale, &nullable); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading the columns of database %s: %w", database, err)
		}
		k := tableKey{database, schema, table}
		t, ok := out[k]
		if !ok {
			t = tableShape{kind: kind, columns: map[string]string{}, constraints: map[string]string{}}
			out[k] = t
		}
		if column.Valid {
			shape := renderDataType(typeName.String, maxLength.Int64, int(precision.Int32), int(scale.Int32))
			if !nullable.Bool {
				shape += " not null"
			}
			t.columns[column.String] = shape
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the columns of database %s: %w", database, err)
	}

	crows, err := db.QueryContext(ctx, shapeConstraintsQuery, string(schemaList))
	if err != nil {
		return nil, fmt.Errorf("reading the constraints of database %s: %w", database, err)
	}
	defer crows.Close()
	for crows.Next() {
		var schema, table, name, def string
		if err := crows.Scan(&schema, &table, &name, &def); err != nil {
			return nil, fmt.Errorf("reading the constraints of database %s: %w", database, err)
		}
		if t, ok := out[tableKey{database, schema, table}]; ok {
			t.constraints[name] = def
		}
	}
	if err := crows.Err(); err != nil {
		return nil, fmt.Errorf("reading the constraints of database %s: %w", database, err)
	}
	return out, nil
}

// Watch polls SQL Server until ctx ends, emitting an event for each table whose schema changed.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerSchemaChanged {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newSchemaWatch(config, connShapeReader{cfg: config}, params)
	if err != nil {
		return err
	}
	interval := time.Duration(defaultSchemaPollMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip does not end the watch.
			log.Warn().Err(err).Msg("Polling SQL Server schemas failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type schemaWatch struct {
	cfg *Config
	r   shapeReader
	// schemas holds the watched schemas of each database.
	schemas map[string][]string
	// last holds each database's shapes from its last successful poll; a database not yet in it has no starting point.
	last map[string]map[tableKey]tableShape
}

func newSchemaWatch(cfg *Config, r shapeReader, params map[string]any) (*schemaWatch, error) {
	w := &schemaWatch{cfg: cfg, r: r, schemas: map[string][]string{}, last: map[string]map[tableKey]tableShape{}}
	var list []string
	switch v := params["schemas"].(type) {
	case []string:
		list = v
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("schemas: %v is not a string", item)
			}
			list = append(list, s)
		}
	}
	for _, s := range list {
		db, schema, ok := strings.Cut(s, ".")
		if !ok || db == "" || schema == "" || strings.Contains(schema, ".") {
			return nil, fmt.Errorf("schemas: %q is not database.schema", s)
		}
		if !slices.Contains(w.schemas[db], schema) {
			w.schemas[db] = append(w.schemas[db], schema)
		}
	}
	if len(w.schemas) == 0 {
		return nil, fmt.Errorf("schemas: name at least one schema to watch")
	}
	return w, nil
}

// poll reads every watched database and emits one event per changed table. A database that cannot be read keeps its previous starting point and reports nothing, so a failed read is never mistaken for dropped tables; the others still report.
func (w *schemaWatch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	dbs := make([]string, 0, len(w.schemas))
	for db := range w.schemas {
		dbs = append(dbs, db)
	}
	sort.Strings(dbs)
	var failed []error
	for _, db := range dbs {
		current, err := w.r.shapes(ctx, db, w.schemas[db])
		if err != nil {
			failed = append(failed, err)
			continue
		}
		previous, started := w.last[db]
		if started {
			for _, ev := range diffShapes(w.cfg, previous, current, now) {
				if err := emit(ev); err != nil {
					return fmt.Errorf("emitting an event for %s: %w", ev.Target.Name, err)
				}
			}
		}
		w.last[db] = current
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d databases could not be read: %w", len(failed), len(dbs), failed[0])
	}
	return nil
}

// changes counts what differs between two maps of name to definition.
func changes(before, after map[string]string) (added, dropped, altered []string) {
	for k, v := range after {
		old, ok := before[k]
		switch {
		case !ok:
			added = append(added, k)
		case old != v:
			altered = append(altered, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			dropped = append(dropped, k)
		}
	}
	sort.Strings(added)
	sort.Strings(dropped)
	sort.Strings(altered)
	return added, dropped, altered
}

// diffShapes returns one event per table created, dropped or changed between two polls of a database, in name order.
func diffShapes(cfg *Config, before, after map[tableKey]tableShape, now time.Time) []pluginsdk.TriggerEvent {
	keys := map[tableKey]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	sorted := make([]tableKey, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.schema != b.schema {
			return a.schema < b.schema
		}
		return a.table < b.table
	})

	empty := tableShape{columns: map[string]string{}, constraints: map[string]string{}}
	var events []pluginsdk.TriggerEvent
	for _, k := range sorted {
		old, hadOld := before[k]
		cur, hasCur := after[k]
		condition := conditionAltered
		switch {
		case !hadOld:
			condition, old = conditionCreated, empty
		case !hasCur:
			condition, cur = conditionDropped, empty
		case old.digest() == cur.digest():
			continue
		}
		addedCols, droppedCols, alteredCols := changes(old.columns, cur.columns)
		addedCons, droppedCons, alteredCons := changes(old.constraints, cur.constraints)
		facts := map[string]any{
			"condition":           condition,
			"database":            k.database,
			"schema":              k.schema,
			"table":               k.table,
			"added_columns":       int64(len(addedCols)),
			"dropped_columns":     int64(len(droppedCols)),
			"altered_columns":     int64(len(alteredCols)),
			"added_constraints":   int64(len(addedCons)),
			"dropped_constraints": int64(len(droppedCons)),
			"altered_constraints": int64(len(alteredCons)),
		}
		kind := cur.kind
		if !hasCur {
			kind = old.kind
		}
		facts["kind"] = relationKinds[kind]
		// The MRN of the asset discovery makes for the relation, when it fits in a fact, so the event links to it.
		if mrn := assetMRN(cfg, tableRef{Type: kind}.assetType(), k.database, k.schema, k.table); len(mrn) <= pluginsdk.MaxTriggerFactLength {
			facts["mrn"] = mrn
		}
		events = append(events, pluginsdk.TriggerEvent{
			Trigger:    triggerSchemaChanged,
			Target:     pluginsdk.TriggerTarget{Kind: kindTable, Namespace: targetPart(k.database), Name: targetPart(k.schema) + "." + targetPart(k.table)},
			Facts:      facts,
			ObservedAt: now,
			// Both shapes are part of the fingerprint, so each change fires once and a table changed back and forth fires each time.
			Fingerprint: pluginsdk.TriggerFingerprint(triggerSchemaChanged, k.database, k.schema, k.table, digestOr(old, hadOld), digestOr(cur, hasCur)),
			Detail:      changeDetail(addedCols, droppedCols, alteredCols, addedCons, droppedCons, alteredCons),
		})
	}
	return events
}

// relationKinds names each sys.objects type the trigger watches.
var relationKinds = map[string]string{"U": "table", "V": "view"}

func digestOr(t tableShape, ok bool) string {
	if !ok {
		return "none"
	}
	return t.digest()
}

// targetPart percent-encodes a name for an event target, which holds printable ASCII without spaces; a plain name passes unchanged.
func targetPart(name string) string {
	return url.PathEscape(name)
}

// changeDetail names the columns and constraints that changed, for people reading the event. The SDK caps it, so a large change is cut short.
func changeDetail(addedCols, droppedCols, alteredCols, addedCons, droppedCons, alteredCons []string) string {
	var parts []string
	for _, p := range []struct {
		label string
		names []string
	}{
		{"added columns", addedCols}, {"dropped columns", droppedCols}, {"altered columns", alteredCols},
		{"added constraints", addedCons}, {"dropped constraints", droppedCons}, {"altered constraints", alteredCons},
	} {
		if len(p.names) > 0 {
			parts = append(parts, p.label+": "+strings.Join(p.names, ", "))
		}
	}
	return strings.Join(parts, "; ")
}
