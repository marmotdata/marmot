package notes_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge"
)

// An edit of an asset reads it, changes it and writes all of it back, so one that began before the person answered ends after.
func TestAnEditThatBeganBeforeAFactWasKeptDoesNotHideIt(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	assets := asset.NewPostgresRepository(w.db, quiet{})
	read, err := assets.Get(t.Context(), e.AssetID)
	require.NoError(t, err)

	_, err = w.decide(e.AssetID, "active", true)
	require.NoError(t, err)
	read.Tags = []string{"finance"}
	require.NoError(t, assets.Update(t.Context(), read))

	_, err = w.entries.Get(t.Context(), e.AssetID)
	require.NoError(t, err, "the fact is in force and nobody can read it")
	_, n, err := w.entries.List(t.Context(), knowledge.ListFilter{Readable: true})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}
