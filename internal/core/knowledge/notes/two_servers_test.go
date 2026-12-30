package notes_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/team"
)

func TestTwoServersNoteTheSameWordsOnce(t *testing.T) {
	w := withColumns(t)
	servers := []*notes.Service{w.notes, notes.New(w.assets, w.entries, docs.NewService(docs.NewPostgresRepository(w.db)), team.NewService(team.NewPostgresRepository(w.db)))}
	for i := range 4 {
		said := fmt.Sprintf("total is in pence since week %d", i)
		var wg sync.WaitGroup
		for _, s := range servers {
			wg.Go(func() {
				_, _ = s.Suggest(t.Context(), w.alice, notes.Suggestion{Statement: said, About: []notes.About{{Asset: "orders"}}}, []string{said}, chat)
			})
		}
		wg.Wait()
	}
	_, waiting, err := w.entries.List(t.Context(), knowledge.ListFilter{Suggested: true})
	require.NoError(t, err)
	assert.Equal(t, 4, waiting)
}
