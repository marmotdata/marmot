package postgresql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The schema_changed trigger polls the catalog of the schemas it watches and reports each table whose columns, column types or constraints changed between two polls. It only ever reads, and needs no event trigger, which only a superuser may create. The first poll records where the watch starts and reports nothing.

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
			{Name: "schemas", Description: "Schemas to watch, each as database.schema, such as shop.public", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 127, Pattern: `[^.]+\.[^.]+`},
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

// shapeReader reads the shapes of every table in some schemas of one database, so a fake can stand in for PostgreSQL in tests.
type shapeReader interface {
	shapes(ctx context.Context, database string, schemas []string) (map[tableKey]tableShape, error)
}

type connShapeReader struct{ cfg *Config }

// Shapes come from pg_catalog rather than information_schema: information_schema.columns leaves out materialized views and any table the user holds no privilege on, so a changed grant would read as dropped tables, and information_schema.table_constraints leaves out tables the user may only read. A relation with no columns still appears, through the outer join. NOT NULL constraints, which PostgreSQL 18 and later list in pg_constraint, are left out because each column's shape already carries its nullability.
var (
	shapeColumnsQuery = `
		SELECT n.nspname, c.relname, c.relkind::text, a.attname,
		       ` + shown(`pg_catalog.format_type(a.atttypid, a.atttypmod)`) + ` || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`
	shapeConstraintsQuery = `
		SELECT n.nspname, c.relname, k.conname, k.contype::text || ' ' || ` + shown(`pg_catalog.pg_get_constraintdef(k.oid)`) + `
		FROM pg_catalog.pg_constraint k
		JOIN pg_catalog.pg_class c ON c.oid = k.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1) AND k.contype <> 'n'`
)

func (r connShapeReader) shapes(ctx context.Context, database string, schemas []string) (map[tableKey]tableShape, error) {
	pool, err := openToolPool(ctx, r.cfg, pluginsdk.ToolRequest{Params: map[string]any{"database": database}, Origin: "trigger:" + triggerSchemaChanged})
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	out := map[tableKey]tableShape{}
	err = readOnly(ctx, pool, func(tx pgx.Tx) error {
		if err := useOwnNames(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, shapeColumnsQuery, schemas)
		if err != nil {
			return fmt.Errorf("reading columns: %w", err)
		}
		for rows.Next() {
			var schema, table, kind string
			var column, shape *string
			if err := rows.Scan(&schema, &table, &kind, &column, &shape); err != nil {
				rows.Close()
				return fmt.Errorf("reading columns: %w", err)
			}
			k := tableKey{database, schema, table}
			t, ok := out[k]
			if !ok {
				t = tableShape{kind: kind, columns: map[string]string{}, constraints: map[string]string{}}
				out[k] = t
			}
			if column != nil && shape != nil {
				t.columns[*column] = *shape
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("reading columns: %w", err)
		}

		if _, err := tx.Exec(ctx, ownNames); err != nil {
			return fmt.Errorf("reading constraints: %w", err)
		}
		crows, err := tx.Query(ctx, shapeConstraintsQuery, schemas)
		if err != nil {
			return fmt.Errorf("reading constraints: %w", err)
		}
		defer crows.Close()
		for crows.Next() {
			var schema, table, name, def string
			if err := crows.Scan(&schema, &table, &name, &def); err != nil {
				return fmt.Errorf("reading constraints: %w", err)
			}
			// Constraints on other kinds of relation, such as a composite type, are left out with them.
			if t, ok := out[tableKey{database, schema, table}]; ok {
				t.constraints[name] = def
			}
		}
		return crows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("reading the schemas of database %s: %w", database, err)
	}
	return out, nil
}

// Watch polls PostgreSQL until ctx ends, emitting an event for each table whose schema changed.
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
			log.Warn().Err(err).Msg("Polling PostgreSQL schemas failed")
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
		if mrn := assetMRN(cfg, assetTypeFor(kind), k.database, k.schema, k.table); len(mrn) <= pluginsdk.MaxTriggerFactLength {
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

// relationKinds names each pg_class relkind the trigger watches.
var relationKinds = map[string]string{"r": "table", "p": "partitioned_table", "v": "view", "m": "materialized_view", "f": "foreign_table"}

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
