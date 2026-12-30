package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
)

func TestASearchPutsWhatReplacesATableBeforeIt(t *testing.T) {
	t.Parallel()
	b := newOrderBench(t)
	b.add("old", "orders")
	b.add("other", "orders_daily")
	b.add("new", "orders_v2")
	pairs := map[string]*asset.Replaced{"old": {ReplacedBy: asset.ReplacedBy{ID: "new", Name: "orders_v2", Confirmed: true}, Newer: []string{"new"}}}
	var fails error
	replaced := func(ctx context.Context, viewer auth.Principal, ids []string) (map[string]*asset.Replaced, error) {
		require.Equal(t, "ana", viewer.DisplayName())
		return pairs, fails
	}
	search := func(f Filter) (ids []string, said *asset.Replaced) {
		t.Helper()
		resp, err := NewService(NewPostgresRepository(b.db, quietRecorder{}), WithReplaced(replaced), WithOrderTime(time.Minute)).Search(t.Context(), f)
		require.NoError(t, err)
		for _, r := range resp.Results {
			ids = append(ids, r.ID)
			if r.ID == "old" {
				said = r.Replaced
			} else {
				assert.Nil(t, r.Replaced)
			}
		}
		return ids, said
	}
	ids, said := search(asked("orders"))
	assert.Equal(t, []string{"new", "old", "other"}, ids)
	assert.Equal(t, pairs["old"], said)

	ids, said = search(asked(""))
	assert.Equal(t, []string{"old", "other", "new"}, ids, "a list without words keeps its order")
	assert.NotNil(t, said)

	visitor := asked("orders")
	visitor.Viewer = someone{"anonymous"}
	ids, said = search(visitor)
	assert.Equal(t, "old", ids[0], "somebody without an account")
	assert.Nil(t, said)

	peek := asked("orders")
	peek.Peek, peek.Limit = true, 3
	first, _ := search(peek)
	peek.Offset = 2
	second, _ := search(peek)
	assert.ElementsMatch(t, []string{"old", "other", "new"}, append(first[:2:2], second...), "nothing is on two pages or on none")

	pairs, fails = nil, errors.New("down")
	ids, _ = search(asked("orders"))
	assert.Equal(t, "old", ids[0])
}
