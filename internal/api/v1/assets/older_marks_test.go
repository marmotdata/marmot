package assets

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func (m *marked) paths(key string) (out []string) {
	l, err := m.h.details.ListFieldAnnotations(m.t.Context(), m.id)
	require.NoError(m.t, err)
	for _, a := range l {
		if a.Schema == key {
			out = append(out, a.Path)
		}
	}
	return out
}

func (m *marked) changeTo(schema map[string]string) {
	_, err := m.db.Exec(m.t.Context(), `UPDATE assets SET schema = $2 WHERE id = $1`, m.id, quoted(schema))
	require.NoError(m.t, err)
}

const shadesObject = `{"type":"object","properties":{"theme":{"type":"string"},"lang":{"type":"string"}}`

func TestAnOlderMarkUnderATitledOption(t *testing.T) {
	m := newMarked(t)
	schema := map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"anyOf":[` + shadesObject + `,"title":"Shade settings"},{"type":"null"}]},"site":` + shadesObject + `}}}`}
	m.with(schema)
	m.before("json_schema", "prefs.Shade settings.theme")
	assert.Equal(t, []string{"prefs.theme"}, m.paths("json_schema"), "where the tab looks for it")
	assert.False(t, m.held("site.theme"), "a field beside it")
	_, left := m.set("json_schema", "prefs.theme", false)
	assert.Empty(t, left, "switched off on its row")
	assert.False(t, m.held("prefs.theme"), "switched off on its row")

	m.with(schema)
	m.before("json_schema", "prefs.Shade settings")
	assert.True(t, m.held("prefs.theme"), "in the option that is marked")

	m.with(map[string]string{"json_schema": `{"oneOf":[` + shadesObject + `,"title":"Changed"}]}`})
	m.before("json_schema", "root.Changed")
	assert.True(t, m.held("theme"), "in the option that is marked, at the top")
	m.with(map[string]string{"json_schema": `{"oneOf":[` + shadesObject + `}]}`})
	m.before("json_schema", "root.Option 1")
	assert.True(t, m.held("theme"), "in the option without a title that is marked, at the top")
}

func TestAnOlderMarkInAnObjectNamedAsItsParent(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"type":"object","properties":{"theme":{"type":"string"},"prefs":{"anyOf":[` + shadesObject + `},{"type":"null"}]}}}}}`})
	m.before("json_schema", "prefs.prefs.Option 1.theme")
	assert.True(t, m.held("prefs.prefs.theme"), "the field that was marked")
	assert.Equal(t, []string{"prefs.prefs.theme"}, m.paths("json_schema"))
}

func TestAMarkOnANameWithASpaceAtItsEnd(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"columns": `[{"column_name":"notes ","data_type":"text"},{"column_name":"id","data_type":"text"}]`})
	code, stored := m.set("columns", "notes ", true)
	require.Equal(t, 200, code)
	assert.True(t, m.held("notes "))
	assert.Equal(t, []string{"notes "}, stored, "where the tab looks for it")
}

func TestAnOlderMarkOfAFieldThatWasAwayForARun(t *testing.T) {
	m := newMarked(t)
	whole := map[string]string{"columns": `[{"name":"prefs.theme","type":"x"},{"name":"site.theme","type":"x"},{"name":"id","type":"x"}]`}
	m.with(whole)
	m.before("columns", "theme")
	require.True(t, m.held("prefs.theme"))
	m.changeTo(map[string]string{"columns": `[{"name":"site.theme","type":"x"},{"name":"id","type":"x"}]`})
	m.set("columns", "id", true)
	m.changeTo(whole)
	assert.True(t, m.held("prefs.theme"))
}

func TestAMarkOnAPlainKeyIsNotOnTheValue(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"key": `"string"`, "value": twoInAvro})
	code, _ := m.set("key", "$", true)
	require.Equal(t, 200, code)
	assert.False(t, m.held("theme"), "of the value")
}

func TestAMarkOnARecordOfSeveral(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"value": `[{"type":"record","name":"A","fields":[{"name":"theme","type":"string"}]},{"type":"record","name":"B","fields":[{"name":"lang","type":"string"}]}]`})
	code, stored := m.set("value", "A", true)
	require.Equal(t, 200, code)
	assert.Equal(t, []string{"A"}, stored, "where the tab looks for it")
	assert.True(t, m.held("theme"))
	assert.False(t, m.held("lang"), "of the other record")
}

func TestAnOlderMarkInYAML(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"s": "type: object\ntitle: User\nproperties:\n  theme:\n    type: string\n"})
	m.before("s", "User.theme")
	assert.Equal(t, []string{"theme"}, m.paths("s"), "where the tab looks for it")
}

func TestManyOlderMarksAreReadFast(t *testing.T) {
	m := newMarked(t)
	var cols []string
	for i := range 1000 {
		cols = append(cols, fmt.Sprintf(`{"column_name":"col_%04d","data_type":"text"}`, i))
	}
	m.with(map[string]string{"columns": "[" + strings.Join(cols, ",") + "]"})
	_, err := m.db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, description) SELECT $1, 'columns', 'col_' || lpad(i::text, 4, '0'), 'said' FROM generate_series(0, 999) i`, m.id)
	require.NoError(t, err)
	start := time.Now()
	require.Len(t, m.paths("columns"), 1000)
	older := time.Since(start)
	_, err = m.db.Exec(t.Context(), `UPDATE asset_field_annotations SET placed = true`)
	require.NoError(t, err)
	start = time.Now()
	require.Len(t, m.paths("columns"), 1000)
	settled := time.Since(start)
	t.Logf("older %v, settled %v", older, settled)
	assert.Less(t, older, 20*settled+50*time.Millisecond)
}

func TestMarksOfMergedAssets(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"value": twoInAvro})
	name, mrn := "shades2", "mrn://table/postgresql/shades2"
	other, err := m.h.assetService.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
	require.NoError(t, err)
	repo := asset.NewPostgresRepository(m.db, noRecorder{})
	_, err = m.db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii, description) VALUES ($1,'value','P.theme',true,'old words'),($1,'value','gone.x',true,NULL)`, other.ID)
	require.NoError(t, err)
	_, err = m.db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, certified, description, placed) VALUES ($1,'value','theme',true,'new words',true)`, m.id)
	require.NoError(t, err)
	require.NoError(t, repo.MergeAssets(t.Context(), other.ID, m.id))
	l, err := m.h.details.ListFieldAnnotations(t.Context(), m.id)
	require.NoError(t, err)
	require.Len(t, l, 2)
	assert.Equal(t, "theme", l[1].Path)
	assert.True(t, l[1].PII && l[1].Certified)
	assert.Contains(t, *l[1].Description, "old words")
	assert.Contains(t, *l[1].Description, "new words")
	assert.True(t, m.held("theme"))
	assert.False(t, m.held("lang"))
}

func TestManySensitiveMarksAreJudgedFast(t *testing.T) {
	var cols []string
	var marks []assetdetail.FieldAnnotation
	for i := range 1000 {
		cols = append(cols, fmt.Sprintf(`{"column_name":"col_%04d","data_type":"text"}`, i))
		marks = append(marks, assetdetail.FieldAnnotation{Schema: "columns", Path: fmt.Sprintf("col_%04d", i), PII: true})
	}
	start := time.Now()
	sensitivity.Describe(&asset.Asset{Schema: map[string]string{"columns": "[" + strings.Join(cols, ",") + "]"}}, nil, marks)
	assert.Less(t, time.Since(start), time.Second)
}

func TestAnOlderMarkFarDownInOptionalObjects(t *testing.T) {
	m := newMarked(t)
	s, name, old := `{"type":"object","properties":{"theme":{"type":"string"}}}`, "theme", "theme"
	for i := range 10 {
		s = fmt.Sprintf(`{"type":"object","properties":{"f%d":{"anyOf":[%s,{"type":"null"}]}}}`, i, s)
		name, old = fmt.Sprintf("f%d.", i)+name, fmt.Sprintf("f%d.Option 1.", i)+old
	}
	m.with(map[string]string{"json_schema": s})
	m.before("json_schema", old)
	assert.True(t, m.held(name))
	assert.Equal(t, []string{name}, m.paths("json_schema"))
}

func TestAnOlderMarkUnderAnOptionNamedAsAField(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"anyOf":[` + shadesObject + `,"title":"tier"},{"type":"object","properties":{"tier":` + shadesObject + `}}}]}}}`})
	m.before("json_schema", "prefs.tier.theme")
	assert.True(t, m.held("prefs.tier.theme"))
	assert.True(t, m.held("prefs.theme"), "of the option called tier")
	assert.False(t, m.held("prefs.lang"))
}

func TestAMarkOnARecordWithANamespace(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"value": `[{"type":"record","name":"A","namespace":"com.x","fields":[{"name":"theme","type":"string"}]},{"type":"record","name":"com.y.B","fields":[{"name":"lang","type":"string"}]}]`})
	code, stored := m.set("value", "com.y.B", true)
	require.Equal(t, 200, code)
	assert.Equal(t, []string{"com.y.B"}, stored)
	assert.True(t, m.held("lang"))
	assert.False(t, m.held("theme"))
}

// The schema tab called an option by what stands after the last dot of its title or description.
func TestAnOlderMarkUnderAnOptionWithADotInItsTitle(t *testing.T) {
	for title, row := range map[string]string{"v1.2": "2", "How it looks. Since v2": " Since v2", "com.example.Shade": "Shade"} {
		m := newMarked(t)
		m.with(map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"anyOf":[` + shadesObject + `,"title":"` + title + `"},{"type":"null"}]},"site":` + shadesObject + `}}}`})
		m.before("json_schema", "prefs."+row)
		assert.True(t, m.held("prefs.theme"), "in the option %q that is marked", title)
		m.with(map[string]string{"json_schema": `{"type":"object","properties":{"prefs":{"anyOf":[` + shadesObject + `,"title":"` + title + `"},{"type":"null"}]},"site":` + shadesObject + `}}}`})
		m.before("json_schema", "prefs."+row+".theme")
		assert.Equal(t, []string{"prefs.theme"}, m.paths("json_schema"), title)
		assert.False(t, m.held("site.theme"), "a field beside it, of %q", title)
	}
}

func TestAnOlderMarkInAListAtTheTop(t *testing.T) {
	m := newMarked(t)
	m.with(map[string]string{"json_schema": `{"type":"array","items":{"$ref":"#/$defs/X"},"$defs":{"X":` + shadesObject + `}}}`})
	m.before("json_schema", "root.root[].theme")
	assert.Equal(t, []string{"theme"}, m.paths("json_schema"))
	assert.True(t, m.held("theme"))
	assert.False(t, m.held("lang"))
}
