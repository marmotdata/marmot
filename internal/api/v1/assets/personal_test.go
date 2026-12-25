package assets

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func said(columns []PersonalColumn) map[string]string {
	out := map[string]string{}
	for _, c := range columns {
		out[c.Path] = c.By
	}
	return out
}

func TestPersonalColumnsSayWhatMarmotGoesBy(t *testing.T) {
	name := "customer"
	a := &asset.Asset{Name: &name, Schema: map[string]string{"columns": `[
		{"column_name":"id"},
		{"column_name":"Email"},
		{"column_name":"ref","tags":["pii"]},
		{"column_name":"note","comment":"the home address"},
		{"column_name":"profile","fields":[{"name":"phone"},{"name":"theme"}]},
		{"column_name":"box","fields":[{"name":"inner"}]},
		{"column_name":"code"},
		{"column_name":"status"},
		{"column_name":"place"}
	]`}}
	about := "holds a salary"
	marks := []assetdetail.FieldAnnotation{
		{Path: "code", Terms: []assetdetail.FieldTerm{{Name: "Personal data"}}},
		{Path: "status", PII: true},
		{Path: "box.inner", PII: true},
		{Path: "id", Certified: true},
		// Its schema doesn't list what is in it
		{Path: "place.email", Certified: true},
	}
	want := map[string]string{
		"Email": "name", "ref": "label", "note": "description", "profile": "field", "profile.phone": "name", "box": "field", "code": "label", "place": "field",
	}
	assert.Equal(t, want, said(personalColumns(a, marks)), "a mark somebody set is theirs to take back, and a table about people says nothing of its columns")

	marks[3].Description = &about
	want["id"] = "description"
	assert.Equal(t, want, said(personalColumns(a, marks)))

	// Whatever is said here is held by the one judge as well
	judged := sensitivity.Describe(a, nil, marks)
	for path := range want {
		assert.True(t, judged.ColumnHeld(path), path)
	}
	for _, c := range judged.Columns {
		if want[c.Name] == "" && c.Name != "status" && c.Name != "box.inner" {
			assert.False(t, judged.ColumnHeld(c.Name), c.Name)
		}
	}
}

func TestPersonalColumnsHeldByAMarkElsewhere(t *testing.T) {
	a := &asset.Asset{Schema: map[string]string{
		"value": `{"type":"record","name":"Order","fields":[{"name":"theme","type":"string"},{"name":"prefs","type":{"type":"record","name":"Prefs","fields":[{"name":"lang","type":"string"}]}}]}`,
		"key":   `{"type":"record","name":"Key","fields":[{"name":"id","type":"string"}]}`,
	}}
	assert.Equal(t, map[string]string{"theme": "field", "prefs": "field", "prefs.lang": "field"},
		said(personalColumns(a, []assetdetail.FieldAnnotation{{Schema: "value", Path: asset.WholeSchema, PII: true}})), "a mark on a whole schema")
	gone := []assetdetail.FieldAnnotation{{Schema: "value", Path: "old.lang", PII: true}}
	assert.Equal(t, map[string]string{"prefs": "field", "prefs.lang": "field"}, said(personalColumns(a, gone)), "a mark on a field that is gone")
	for path := range said(personalColumns(a, gone)) {
		assert.True(t, sensitivity.Describe(a, nil, gone).ColumnHeld(path), path)
	}
}

func TestPersonalColumnsOfAWideTable(t *testing.T) {
	var columns []map[string]string
	for i := range 2000 {
		columns = append(columns, map[string]string{"column_name": fmt.Sprintf("measure_%d", i), "comment": "how much was read"})
	}
	raw, err := json.Marshal(columns)
	require.NoError(t, err)
	start := time.Now()
	assert.Empty(t, personalColumns(&asset.Asset{Schema: map[string]string{"columns": string(raw)}}, nil))
	t.Log(time.Since(start))
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestPersonalColumnsWhoseNamesDifferInCaseAlone(t *testing.T) {
	var columns []map[string]string
	for i := range 4096 {
		name := []byte("measurements")
		for bit := range name {
			if i>>bit&1 == 1 {
				name[bit] -= 'a' - 'A'
			}
		}
		columns = append(columns, map[string]string{"column_name": string(name), "comment": "how much was read"})
	}
	columns[7]["comment"] = "the home address"
	raw, err := json.Marshal(columns)
	require.NoError(t, err)
	start := time.Now()
	assert.Len(t, personalColumns(&asset.Asset{Schema: map[string]string{"columns": string(raw)}}, nil), 4096, "two spellings are one column to the judge")
	t.Log(time.Since(start))
	assert.Less(t, time.Since(start), 3*time.Second)
}

func TestAHeldColumnWithAnotherMarkerIsStillToldToBeHeld(t *testing.T) {
	a := &asset.Asset{Schema: map[string]string{"columns": `[{"column_name":"settings.theme"},{"column_name":"lang"}]`}}
	certified := assetdetail.FieldAnnotation{Schema: "columns", Path: "settings.theme", Certified: true}
	for name, mark := range map[string]assetdetail.FieldAnnotation{
		"a mark on a field that is gone": {Schema: "columns", Path: "old.theme", PII: true},
		"a mark on the whole schema":     {Schema: "columns", Path: asset.WholeSchema, PII: true},
	} {
		got := said(personalColumns(a, []assetdetail.FieldAnnotation{mark, certified}))
		assert.Equal(t, "field", got["settings.theme"], name)
		assert.True(t, sensitivity.Describe(a, nil, []assetdetail.FieldAnnotation{mark, certified}).ColumnHeld("settings.theme"), name)
		certified.PII = true
		assert.NotContains(t, said(personalColumns(a, []assetdetail.FieldAnnotation{mark, certified})), "settings.theme", "its own mark is somebody's to take back")
		certified.PII = false
	}
	assert.Empty(t, personalColumns(a, []assetdetail.FieldAnnotation{certified}))
}
