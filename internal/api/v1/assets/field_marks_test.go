package assets

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// marked is an asset with a schema whose fields are marked through the API and then judged as before anything of it goes to a model.
type marked struct {
	t      *testing.T
	db     *pgxpool.Pool
	h      *Handler
	lookup sensitivity.Lookup
	judge  sensitivity.Classifier
	id     string
}

const markedMRN = "mrn://table/postgresql/shades"

func newMarked(t *testing.T) *marked {
	t.Helper()
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	name, mrn := "shades", markedMRN
	a, err := svc.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
	require.NoError(t, err)
	details := assetdetail.NewStore(db)
	lookup := sensitivity.NewLookup(svc, details, nil)
	return &marked{t: t, db: db, h: &Handler{assetService: svc, details: details}, lookup: lookup, judge: sensitivity.NewClassifier(lookup), id: a.ID}
}

// with gives the asset another schema and takes every marker away.
func (m *marked) with(schema map[string]string) {
	raw, err := json.Marshal(schema)
	require.NoError(m.t, err)
	_, err = m.db.Exec(m.t.Context(), `UPDATE assets SET schema = $2 WHERE id = $1`, m.id, raw)
	require.NoError(m.t, err)
	_, err = m.db.Exec(m.t.Context(), `DELETE FROM asset_field_annotations WHERE asset_id = $1`, m.id)
	require.NoError(m.t, err)
}

func (m *marked) as(p auth.Principal, method string, body any, handle http.HandlerFunc) *httptest.ResponseRecorder {
	raw, err := json.Marshal(body)
	require.NoError(m.t, err)
	r := httptest.NewRequest(method, "/api/v1/assets/field-annotations/"+m.id, strings.NewReader(string(raw)))
	if p != nil {
		r = r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, p))
	}
	r.SetPathValue("id", m.id)
	w := httptest.NewRecorder()
	handle(w, r)
	return w
}

func (m *marked) set(key, path string, pii bool) (int, []string) {
	w := m.as(auth.NewServiceAccountPrincipal("sa1", "automation", nil, nil), http.MethodPut, map[string]any{"schema": key, "path": path, "pii": pii}, m.h.setFieldAnnotation)
	var out FieldAnnotationsResponse
	if w.Code == http.StatusOK {
		require.NoError(m.t, json.Unmarshal(w.Body.Bytes(), &out))
	}
	var paths []string
	for _, a := range out.Annotations {
		paths = append(paths, a.Path)
	}
	return w.Code, paths
}

// before stores a marker as the release before did.
func (m *marked) before(key, path string) {
	_, err := m.db.Exec(m.t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii, updated_by) VALUES ($1, $2, $3, true, 'ada')`, m.id, key, path)
	require.NoError(m.t, err)
}

func (m *marked) held(field string) bool {
	a, err := m.lookup.Asset(m.t.Context(), markedMRN)
	require.NoError(m.t, err)
	return a.ColumnHeld(field)
}

func (m *marked) queryHeld(statement string) bool {
	return m.judge.Classify(m.t.Context(), sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{markedMRN}, Source: "warehouse", Statement: statement, Columns: []string{"v"}}).Class != sensitivity.Clean
}

const (
	twoFields = `{"type":"object","properties":{"theme":{"type":"string"},"lang":{"type":"string"}}}`
	twoInAvro = `{"type":"record","name":"P","fields":[{"name":"theme","type":"string"},{"name":"lang","type":"string"}]}`
)

// The field marked is called theme everywhere, in prefs where it can be, and lang beside it is not marked.
func TestAMarkOnANestedFieldHoldsItWhateverItsSchemaIsWrittenIn(t *testing.T) {
	m := newMarked(t)
	for name, c := range map[string]struct {
		schema map[string]string
		key    string
		// sent are the names the schema tab sends for the field, its own path first and then what it was called before.
		sent  []string
		field string
	}{
		"a list of columns":                   {schema: map[string]string{"columns": `[{"column_name":"theme","data_type":"text"},{"column_name":"lang","data_type":"text"}]`}, sent: []string{"theme"}, field: "theme"},
		"Elasticsearch and OpenSearch":        {schema: map[string]string{"columns": `[{"name":"prefs.theme","type":"keyword"},{"name":"prefs.lang","type":"keyword"}]`}, sent: []string{"prefs.theme", "theme"}, field: "prefs.theme"},
		"MongoDB, with the object it is in":   {schema: map[string]string{"columns": `[{"column_name":"prefs","data_type":"object"},{"column_name":"prefs.theme","data_type":"string"},{"column_name":"prefs.lang","data_type":"string"}]`, "indexes": `[{"name":"prefs.theme"}]`}, sent: []string{"prefs.theme", "theme"}, field: "prefs.theme"},
		"ClickHouse Nested":                   {schema: map[string]string{"columns": `[{"column_name":"prefs.theme","data_type":"Array(String)"},{"column_name":"prefs.lang","data_type":"Array(String)"}]`}, sent: []string{"prefs.theme", "theme"}, field: "prefs.theme"},
		"JSON Schema and BigQuery STRUCT":     {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs":` + twoFields + `}}`}, sent: []string{"prefs.theme"}, field: "prefs.theme"},
		"a list of objects":                   {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"type":"array","items":` + twoFields + `}}}`}, sent: []string{"prefs.theme", "prefs[].theme"}, field: "prefs[].theme"},
		"JSON Schema with a reference":        {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"$ref":"#/definitions/P"}},"definitions":{"P":` + twoFields + `}}`}, sent: []string{"prefs.theme"}, field: "prefs.theme"},
		"a list of what a reference leads to": {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"type":"array","items":{"$ref":"#/definitions/P"}}},"definitions":{"P":` + twoFields + `}}`}, sent: []string{"prefs.theme", "prefs.prefs[].theme"}, field: "prefs[].theme"},
		"JSON Schema made of parts":           {schema: map[string]string{"json_schema": `{"allOf":[{"type":"object","properties":{"id":{"type":"string"}}},{"type":"object","properties":{"prefs":{"allOf":[` + twoFields + `]}}}]}`}, sent: []string{"prefs.theme", "theme"}, field: "prefs.theme"},
		"one of several options":              {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"anyOf":[` + twoFields + `,{"type":"null"}]}}}`}, sent: []string{"prefs.theme", "prefs.Option 1.theme"}, field: "prefs.theme"},
		"a dot in a property's name":          {schema: map[string]string{"json_schema": `{"type":"object","properties":{"prefs.theme":{"type":"string"},"prefs.lang":{"type":"string"}}}`}, sent: []string{"prefs.theme", "theme"}, field: "prefs.theme"},
		"an Avro record":                      {schema: map[string]string{"value": twoInAvro}, sent: []string{"theme", "P.theme"}, field: "theme"},
		"a record in an Avro record":          {schema: map[string]string{"value": `{"type":"record","name":"User","fields":[{"name":"prefs","type":` + twoInAvro + `}]}`}, sent: []string{"prefs.theme", "User.prefs.theme"}, field: "prefs.theme"},
		"an optional record in an Avro one":   {schema: map[string]string{"value": `{"type":"record","name":"User","fields":[{"name":"prefs","type":["null",` + twoInAvro + `]}]}`}, sent: []string{"prefs.theme", "User.prefs.theme"}, field: "prefs.theme"},
	} {
		for _, sent := range c.sent {
			t.Run(name+", sent as "+sent, func(t *testing.T) {
				m.t = t
				m.with(c.schema)
				key := "columns"
				for k := range c.schema {
					if k != "indexes" {
						key = k
					}
				}
				require.False(t, m.held(c.field), "nothing is marked yet")
				code, stored := m.set(key, sent, true)
				require.Equal(t, http.StatusOK, code)
				plain := strings.ReplaceAll(c.field, "[]", "")
				assert.Equal(t, []string{plain}, stored)
				beside := strings.Replace(c.field, "theme", "lang", 1)
				assert.True(t, m.held(c.field), "the field")
				assert.False(t, m.held(beside), "the one beside it")

				column, other, whole := "theme", "lang", ""
				if strings.HasPrefix(plain, "prefs.") {
					column, other, whole = "prefs->>'theme'", "prefs->>'lang'", "prefs"
				}
				assert.True(t, m.queryHeld("SELECT "+column+" AS v FROM shades"), "a query of the field")
				if whole != "" {
					assert.True(t, m.queryHeld("SELECT prefs AS v FROM shades"), "a query of what it is in")
				} else {
					assert.False(t, m.queryHeld("SELECT "+other+" AS v FROM shades"), "a query of the one beside it")
				}

				code, stored = m.set(key, sent, false)
				require.Equal(t, http.StatusOK, code)
				assert.Empty(t, stored, "taken off by the same name")
				assert.False(t, m.held(c.field))

				m.before(key, sent)
				assert.True(t, m.held(c.field), "marked before the upgrade")
				assert.False(t, m.held(beside))
				code, stored = m.set(key, plain, false)
				require.Equal(t, http.StatusOK, code)
				assert.Empty(t, stored, "taken off after the upgrade")
				assert.False(t, m.held(c.field))
			})
		}
	}
}

func TestAMarkOnAProtobufFieldHoldsIt(t *testing.T) {
	m := newMarked(t)
	schema := map[string]string{"value": "syntax = \"proto3\";\nmessage User {\n  string theme = 1;\n  string lang = 2;\n}\n"}
	for _, path := range []string{"User.theme", "User", "$"} {
		m.with(schema)
		code, stored := m.set("value", path, true)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, []string{path}, stored)
		assert.True(t, m.held("theme"), path)
		assert.True(t, m.queryHeld("SELECT theme AS v FROM shades"), path)
	}
}

func TestAMarkThatMayMeanSeveralFields(t *testing.T) {
	m := newMarked(t)
	index := map[string]string{"columns": `[{"name":"theme","type":"keyword"},{"name":"prefs.theme","type":"keyword"},{"name":"site.theme","type":"keyword"},{"name":"site.lang","type":"keyword"}]`}

	m.with(index)
	m.before("columns", "theme")
	for _, f := range []string{"theme", "prefs.theme", "site.theme"} {
		assert.True(t, m.held(f), "marked before the upgrade under a name that three had: %s", f)
	}
	assert.False(t, m.held("site.lang"))
	code, stored := m.set("columns", "site.theme", false)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, []string{"prefs.theme", "theme"}, stored, "the others keep theirs")
	assert.False(t, m.held("site.theme"))
	assert.True(t, m.held("prefs.theme"))

	m.with(index)
	code, _ = m.set("columns", "theme", true)
	require.Equal(t, http.StatusOK, code)
	assert.True(t, m.held("theme"))
	assert.False(t, m.held("prefs.theme"), "marked by its own name since")

	m.with(map[string]string{"columns": `[{"name":"prefs.theme","type":"keyword"},{"name":"site.theme","type":"keyword"}]`})
	code, _ = m.set("columns", "theme", true)
	assert.Equal(t, http.StatusBadRequest, code, "a name that two fields share is no name")
}

func TestAMarkWhoseFieldIsGoneHoldsEveryFieldOfItsLastName(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"columns": `[{"name":"prefs.theme","type":"keyword"},{"name":"site.lang","type":"keyword"}]`})
	code, _ := m.set("columns", "prefs.theme", true)
	require.Equal(t, http.StatusOK, code)
	_, err := m.db.Exec(t.Context(), `UPDATE assets SET schema = '{"columns": "[{\"name\":\"settings.theme\",\"type\":\"keyword\"},{\"name\":\"site.lang\",\"type\":\"keyword\"}]"}' WHERE id = $1`, m.id)
	require.NoError(t, err)
	assert.True(t, m.held("settings.theme"))
	assert.False(t, m.held("site.lang"))
	assert.True(t, m.queryHeld("SELECT settings->>'theme' AS v FROM shades"))
}

func TestAMarkOnTheWholeOfASchemaHoldsItsFields(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"value": twoInAvro, "key": `{"type":"record","name":"K","fields":[{"name":"batch","type":"string"}]}`})
	for _, whole := range []string{"$", "P"} {
		code, stored := m.set("value", whole, true)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, []string{"$"}, stored)
		assert.True(t, m.held("theme"))
		assert.True(t, m.held("lang"))
		assert.False(t, m.held("batch"), "of the other schema")
		code, stored = m.set("value", whole, false)
		require.Equal(t, http.StatusOK, code)
		assert.Empty(t, stored)
	}
}

// field is one of a random schema.
type field struct {
	name string
	// list is set where there are many of it.
	list bool
	in   []*field
}

// Few names, so that many fields share a last one
var shades = []string{"theme", "lang", "tier", "zone", "batch", "grade"}

func someFields(r *rand.Rand, depth int) []*field {
	var out []*field
	for _, i := range r.Perm(len(shades))[:1+r.IntN(4)] {
		f := &field{name: shades[i]}
		if depth < 3 && r.IntN(3) == 0 {
			f.in, f.list = someFields(r, depth+1), r.IntN(3) == 0
		}
		out = append(out, f)
	}
	return out
}

// names are every field's name, with the signs of lists.
func names(fields []*field, above string) []string {
	var out []string
	for _, f := range fields {
		out = append(out, above+f.name)
		sign := ""
		if f.list {
			sign = "[]"
		}
		out = append(out, names(f.in, above+f.name+sign+".")...)
	}
	return out
}

func quoted(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// Each writes the fields as a source of its kind does and says what the schema tab called one before.
var kinds = map[string]struct {
	key    string
	write  func(r *rand.Rand, fields []*field) string
	before func(name string) string
}{
	"a flat list": {key: "columns", write: func(_ *rand.Rand, fields []*field) string {
		var out []map[string]string
		for _, n := range names(fields, "") {
			out = append(out, map[string]string{"column_name": strings.ReplaceAll(n, "[]", ""), "data_type": "text"})
		}
		return quoted(out)
	}, before: func(name string) string { return name[strings.LastIndex(name, ".")+1:] }},
	"JSON Schema": {key: "json_schema", write: func(r *rand.Rand, fields []*field) string {
		defs := map[string]any{}
		doc := inJSON(r, fields, defs)
		doc["definitions"] = defs
		return quoted(doc)
	}},
	"Avro": {key: "value", write: func(r *rand.Rand, fields []*field) string {
		n := 0
		return quoted(inAvro(r, "User", fields, &n))
	}, before: func(name string) string { return "User." + strings.ReplaceAll(name, "[]", "") }},
}

func inJSON(r *rand.Rand, fields []*field, defs map[string]any) map[string]any {
	properties := map[string]any{}
	for _, f := range fields {
		if f.in == nil {
			properties[f.name] = map[string]any{"type": "string"}
			continue
		}
		inner := inJSON(r, f.in, defs)
		switch r.IntN(5) {
		case 0:
			name := fmt.Sprintf("D%d", len(defs))
			defs[name] = inner
			inner = map[string]any{"$ref": "#/definitions/" + name}
		case 1:
			inner = map[string]any{"allOf": []any{inner}}
		case 2:
			inner = map[string]any{"anyOf": []any{map[string]any{"type": "null"}, inner}}
		}
		if f.list {
			inner = map[string]any{"type": "array", "items": inner}
		}
		properties[f.name] = inner
	}
	return map[string]any{"type": "object", "properties": properties}
}

func inAvro(r *rand.Rand, name string, fields []*field, n *int) map[string]any {
	var out []any
	for _, f := range fields {
		var typ any = "string"
		if f.in != nil {
			*n++
			typ = inAvro(r, fmt.Sprintf("R%d", *n), f.in, n)
			if f.list {
				typ = map[string]any{"type": "array", "items": typ}
			}
			if r.IntN(3) == 0 {
				typ = []any{"null", typ}
			}
		}
		out = append(out, map[string]any{"name": f.name, "type": typ})
	}
	return map[string]any{"type": "record", "name": name, "fields": out}
}

// A mark holds its field, what that is in and what is in it, and nothing else, whichever field of whichever schema it is on.
func TestAMarkHoldsItsFieldAndNoOtherInAnySchema(t *testing.T) {
	m := newMarked(t)
	for kind, k := range kinds {
		t.Run(kind, func(t *testing.T) {
			m.t = t
			for seed := range uint64(60) {
				r := rand.New(rand.NewPCG(seed, 7)) //nolint:gosec // the same schemas each time
				fields := someFields(r, 0)
				all := names(fields, "")
				raw := k.write(r, fields)
				m.with(map[string]string{k.key: raw})
				on := all[r.IntN(len(all))]
				path := strings.ReplaceAll(on, "[]", "")
				code, stored := m.set(k.key, path, true)
				require.Equal(t, http.StatusOK, code, "%s in %s", on, raw)
				require.Equal(t, []string{path}, stored, "%s in %s", on, raw)
				m.holdsOnly(all, []string{path}, raw)

				if k.before == nil {
					continue
				}
				// The same field marked before the upgrade: with it every field that had the same name in the schema tab
				old := k.before(path)
				var meant []string
				for _, n := range all {
					if n := strings.ReplaceAll(n, "[]", ""); k.before(n) == old {
						meant = append(meant, n)
					}
				}
				m.with(map[string]string{k.key: raw})
				m.before(k.key, old)
				m.holdsOnly(all, meant, raw)
				code, stored = m.set(k.key, path, true)
				require.Equal(t, http.StatusOK, code)
				slices.Sort(meant)
				require.Equal(t, meant, stored, "%s in %s", old, raw)
			}
		})
	}
}

func (m *marked) holdsOnly(all, on []string, raw string) {
	m.t.Helper()
	a, err := m.lookup.Asset(m.t.Context(), markedMRN)
	require.NoError(m.t, err)
	for _, name := range all {
		n := strings.ReplaceAll(name, "[]", "")
		want := slices.ContainsFunc(on, func(o string) bool {
			return n == o || strings.HasPrefix(n, o+".") || strings.HasPrefix(o, n+".")
		})
		require.Equal(m.t, want, a.ColumnHeld(name), "%s with %v marked in %s", name, on, raw)
	}
}
