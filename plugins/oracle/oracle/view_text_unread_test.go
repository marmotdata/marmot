package oracle

import (
	"database/sql"
	"database/sql/driver"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A view whose text can't be read is named with the type of its links, so that Marmot keeps the ones it has.
func TestAViewWhoseTextCannotBeReadIsNamed(t *testing.T) {
	o := hr()
	o.rows["VIEWS"] = [][]driver.Value{{"HR", "V_ONE", int64(5), nil, nil}, {"HR", "V_TWO", int64(5), "SELECT id FROM employees", nil}}
	o.rows["MVIEWS"] = [][]driver.Value{{"HR", "MV_SALES", nil, nil, nil, nil, nil, nil}}
	db := sql.OpenDB(o)
	t.Cleanup(func() { _ = db.Close() })
	config := &Config{IncludeViews: true, IncludeMaterializedViews: true}
	config.Host, config.ServiceName = "db", "XE"
	d := &discovery{source: &Source{config: config, db: db}, objects: map[objectRef]string{}, edges: map[string]struct{}{}}
	require.NoError(t, d.discoverSchema(t.Context(), schemaRow{Name: "HR"}))

	d.addViewLineage(t.Context())
	assert.Empty(t, d.notRead, "a Marmot that can't keep links would fail the run")

	d.addViewLineage(pluginsdk.AcceptNotRead(t.Context()))
	const reason = "The SQL of 2 views could not be read, so the links it gives stay as they were. A login with SELECT_CATALOG_ROLE can read it."
	assert.ElementsMatch(t, []pluginsdk.NotRead{
		{Under: d.objects[objectRef{Owner: "HR", Name: "V_ONE"}], Type: "VIEW_OF", Reason: reason},
		{Under: d.objects[objectRef{Owner: "HR", Name: "MV_SALES"}], Type: "VIEW_OF", Reason: reason},
	}, d.notRead)
	linked := false
	for _, e := range d.lineage {
		linked = linked || e.Type == "VIEW_OF" && e.Target == d.objects[objectRef{Owner: "HR", Name: "V_TWO"}]
	}
	assert.True(t, linked, "the view that was read is linked")
}
