package assetlinks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A link that no longer holds may wait long to be taken away while others send much. It is told no more from the moment it doesn't hold.
func TestALinkThatWaitsToBeTakenAwayIsNotTold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""), f.asset("inner", "home", []string{lokiName}, homeCluster))
	f.charts(1200, "one")
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName))
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	assert.Equal(t, []string{"inner"}, ends(f.of(reader, "ds")))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "c7")))
	assert.Equal(t, counted, f.of(reader, "loki").Total)

	links := f.number(`SELECT count(*) FROM asset_links`)
	f.exec(`UPDATE source_places SET said_scope = ''`)
	assert.Empty(t, ends(f.of(reader, "ds")), "somebody took back where its source runs")
	assert.Empty(t, ends(f.of(reader, "inner")))
	_, err := f.Record(ctx, Run{Writer: writerOf("lab"), Standing: RanHere, Here: true, Assets: []Said{f.asset("lab-loki", "lab", []string{hub}, "")}})
	require.NoError(t, err)
	assert.Empty(t, ends(f.of(reader, "c7")), "another answers as well")
	assert.Zero(t, f.of(reader, "loki").Total)
	assert.Equal(t, links, f.number(`SELECT count(*) FROM asset_links`), "nothing was looked at again")
}
