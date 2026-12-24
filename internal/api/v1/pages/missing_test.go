package pages

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	open  = "SELECT count(*) AS open_parcels FROM parcels WHERE open"
	stuck = "SELECT count(*) AS stuck_parcels FROM scans WHERE stuck"
)

// twoCounts is an answer that shows one count and folds the other, which its words give too.
func twoCounts(f *fixture) *testerSource {
	data := &testerSource{
		columns: map[string][]string{open: {"open_parcels"}, stuck: {"stuck_parcels"}},
		rows:    map[string][][]any{open: {{int64(4210)}}, stuck: {{int64(1388)}}},
		errs:    map[string]error{},
	}
	f.serve(data, &config.Config{})
	f.answered(data, "How many parcels are open?", "4,210 parcels are open and 1,388 are stuck.",
		assistant.QueryCard{Source: "Depots", Statement: open}, assistant.QueryCard{Source: "Scans", Statement: stuck})
	folded := f.chats.answer.Cards[1]
	folded.Source, folded.Superseded = "Scans", true
	return data
}

func TestAPageSaysWhichResultIsMissing(t *testing.T) {
	f := newFixture(t, true)
	data := twoCounts(f)
	data.errs[stuck] = errors.New("dial tcp 10.0.0.7:5432: connection refused")
	p := f.made()

	require.Len(t, p.Parts, 3)
	assert.Equal(t, []string{"1,388"}, p.Parts[0].Stale)
	assert.False(t, p.Parts[0].Hidden)
	assert.Nil(t, p.Parts[0].WrittenFor, "one line says what is missing")
	assert.Equal(t, [][]string{{"4210"}}, p.Parts[1].Result.Rows)
	assert.Nil(t, p.Parts[2].Result)
	assert.Equal(t, &Missing{Source: "Scans", Columns: []string{"stuck_parcels"}}, p.Parts[2].Missing)
	assert.Equal(t, "source_failed", p.Parts[2].Failed)
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "10.0.0.7")

	// Someone it is shared with sees what there is, and nothing of a source that failed
	f.want(200, f.ana, "POST", "/"+p.ID+"/sharing", `{"kind":"user","id":"`+f.id("ben")+`"}`, nil)
	w := f.call(f.ben, "GET", "/"+p.ID, "")
	require.Equal(t, 200, w.Code)
	assert.NotContains(t, w.Body.String(), "Scans")
	assert.NotContains(t, w.Body.String(), "failed")
	assert.Contains(t, w.Body.String(), "1,388", "the words still say it, with what no figure holds named")

	delete(data.errs, stuck)
	p = f.change(p, "refresh")
	assert.Nil(t, p.Parts[2].Missing)
	assert.Empty(t, p.Parts[2].Failed)
	assert.Equal(t, [][]string{{"1388"}}, p.Parts[2].Result.Rows)
	assert.Empty(t, p.Parts[0].Stale)
}

func TestARefreshThatLosesAResultShowsTheLastOne(t *testing.T) {
	f := newFixture(t, true)
	data := twoCounts(f)
	p := f.made()
	made := p.TakenAt
	assert.Nil(t, p.Parts[0].WrittenFor)
	f.want(200, f.ana, "POST", "/"+p.ID+"/sharing", `{"kind":"user","id":"`+f.id("ben")+`"}`, nil)

	data.errs[open] = errors.New("connection refused")
	p = f.change(p, "refresh")
	assert.True(t, p.TakenAt.After(made))
	kept := p.Parts[1]
	assert.Equal(t, [][]string{{"4210"}}, kept.Result.Rows)
	assert.Equal(t, "source_failed", kept.Failed)
	require.NotNil(t, kept.ReadAt)
	assert.True(t, made.Equal(*kept.ReadAt))
	assert.Nil(t, p.Parts[2].ReadAt)
	require.NotNil(t, p.Parts[0].WrittenFor)
	assert.True(t, made.Equal(*p.Parts[0].WrittenFor))

	var seen Page
	f.want(200, f.ben, "GET", "/"+p.ID, "", &seen)
	require.NotNil(t, seen.Parts[1].ReadAt, "everyone is told how old it is")
	assert.Empty(t, seen.Parts[1].Failed)

	delete(data.errs, open)
	p = f.change(p, "refresh")
	assert.Nil(t, p.Parts[1].ReadAt)
	assert.Nil(t, p.Parts[0].WrittenFor)
}

func TestSomeoneOutsideIsToldHowOldAKeptResultIs(t *testing.T) {
	f := newFixture(t, true)
	data := twoCounts(f)
	p := f.made()
	f.asAdmin("ben")
	f.want(200, f.ben, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	var link MadeLink
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &link)

	data.errs[open] = errors.New("connection refused")
	f.change(p, "refresh")
	w := f.outside(link.Token)
	require.Equal(t, 200, w.Code)
	var out OutsidePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.NotNil(t, out.Parts[1].ReadAt)
	assert.True(t, p.TakenAt.Equal(*out.Parts[1].ReadAt))
	for _, inside := range []string{"source_failed", "depots", "Scans"} {
		assert.NotContains(t, w.Body.String(), inside)
	}
}
