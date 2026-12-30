package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first run of an owner takes the assets over from the runs before owners. Where the catalog refuses a write meanwhile, they must not be taken for ones that nobody finds.
func TestAnAssetStaysWhenItsNewOwnerCannotBeRecorded(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.owner = ""
	views := source{"shop": {"a": {"", 1}, "b": {"select 'b'", 1}}}
	e.run(t, views)
	before := e.view(t, "a").ID
	e.owner = "user:1"
	e.refuse(t, "assets FOR EACH ROW")
	e.run(t, views)
	e.exec(t, `DROP TRIGGER refuse ON assets`)
	for range 2 {
		assert.Equal(t, before, e.view(t, "a").ID)
		list, err := e.assets.Contributions(context.Background(), before)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Contains(t, list[0].Writer, "user:1")
		e.run(t, views)
	}
}

// Where not even the words can be recorded, the earlier owner keeps the asset.
func TestAnAssetStaysWithItsEarlierOwnerWhenNothingCanBeRecorded(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.owner = ""
	views := source{"shop": {"a": {"", 1}, "b": {"select 'b'", 1}}}
	e.run(t, views)
	before := e.view(t, "a").ID
	e.owner = "user:1"
	e.exec(t, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$; CREATE TRIGGER refuse BEFORE INSERT ON asset_contributions FOR EACH ROW EXECUTE FUNCTION refuse()`)
	e.run(t, views)
	e.exec(t, `DROP TRIGGER refuse ON asset_contributions`)
	assert.Equal(t, before, e.view(t, "a").ID)
	e.run(t, views)
	assert.Equal(t, before, e.view(t, "a").ID)
}
