package postgresql

import (
	"context"
	"fmt"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The keys of one table read from a real PostgreSQL: to itself, to another schema, of several columns not in the table's own order, two to one table, and to a partitioned table, whose copies for each partition are not keys anybody declared.
func TestDiscoverForeignKeys_SaysWhichColumnPointsWhere(t *testing.T) {
	const schema, other = "marmot_test_keys", "marmot_test_keys_ref"
	conn, raw, db := testDB(t, schema)
	testDB(t, other)
	ctx := context.Background()
	_, err := conn.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE %[2]s.bins (code text, warehouse text, PRIMARY KEY (warehouse, code));
		CREATE TABLE %[2]s.events (id int, day date, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
		CREATE TABLE %[2]s.events_1 PARTITION OF %[2]s.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
		CREATE TABLE %[1]s.staff (
			id int PRIMARY KEY,
			manager_id int CONSTRAINT a_manager REFERENCES %[1]s.staff (id),
			mentor_id int CONSTRAINT b_mentor REFERENCES %[1]s.staff (id),
			bin_code text, bin_warehouse text, event_id int, event_day date,
			CONSTRAINT c_bin FOREIGN KEY (bin_warehouse, bin_code) REFERENCES %[2]s.bins (warehouse, code),
			CONSTRAINT d_event FOREIGN KEY (event_id, event_day) REFERENCES %[2]s.events (id, day)
		)`, schema, other))
	require.NoError(t, err)

	s := &Source{}
	s.config, err = parseConfig(raw)
	require.NoError(t, err)
	require.NoError(t, s.initConnection(ctx, db))
	t.Cleanup(s.closeConnection)
	edges, keys, err := s.discoverForeignKeys(ctx, db)
	require.NoError(t, err)

	staff := assetMRN(s.config, "Table", db, schema, "staff")
	assert.Equal(t, []foreignKey{
		{Name: "a_manager", Columns: []string{"manager_id"}, ReferencedTable: schema + ".staff", ReferencedColumns: []string{"id"}},
		{Name: "b_mentor", Columns: []string{"mentor_id"}, ReferencedTable: schema + ".staff", ReferencedColumns: []string{"id"}},
		{Name: "c_bin", Columns: []string{"bin_warehouse", "bin_code"}, ReferencedTable: other + ".bins", ReferencedColumns: []string{"warehouse", "code"}},
		{Name: "d_event", Columns: []string{"event_id", "event_day"}, ReferencedTable: other + ".events", ReferencedColumns: []string{"id", "day"}},
	}, listed(staff, keys)["foreign_keys"])

	var targets []string
	for _, e := range edges {
		if e.Source == staff {
			targets = append(targets, e.Target)
		}
	}
	assert.ElementsMatch(t, []string{
		assetMRN(s.config, "Table", db, other, "bins"),
		assetMRN(s.config, "Table", db, other, "events"),
		assetMRN(s.config, "Table", db, other, "events_1"),
	}, targets, "the edges stay as they were, without one from the table to itself")
}

func TestAddForeignKeys_BoundsWhatOneTableLists(t *testing.T) {
	var many []foreignKey
	for i := range maxForeignKeys + 3 {
		many = append(many, foreignKey{Name: fmt.Sprintf("fk_%03d", i)})
	}
	metadata := listed("t", map[string][]foreignKey{"t": many})
	assert.Len(t, metadata["foreign_keys"], maxForeignKeys)
	assert.Equal(t, maxForeignKeys+3, metadata["foreign_key_count"])

	assert.Empty(t, listed("t", nil), "a table without keys says nothing about them")
}

func listed(mrn string, keys map[string][]foreignKey) map[string]any {
	a := pluginsdk.Asset{MRN: &mrn, Metadata: map[string]any{}}
	addForeignKeys([]pluginsdk.Asset{a}, keys)
	return a.Metadata
}
