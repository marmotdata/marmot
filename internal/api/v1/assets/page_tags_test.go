package assets

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The asset page changes one tag at a time. A whole list may be an old one, so leaving out what a source sends doesn't take it off.
func TestAWholeListOfTagsLeavesASourcesTagsOnAndOneTakenOffStaysOff(t *testing.T) {
	e := newPageEnv(t)
	source := func(tags ...string) {
		in := typed("Table")
		in.Tags = tags
		e.send(in)
	}
	source("daily", "finance")
	id := e.table("old").ID
	tags := func() []string { return e.table("old").Tags }

	e.as(pageAna, e.h.updateAsset, id, map[string]any{"tags": []string{"daily", "from-ana"}})
	assert.ElementsMatch(t, []string{"daily", "finance", "from-ana"}, tags(), "a client with an old list")

	e.as(pageBob, e.h.addTag, id, map[string]any{"tag": "from-bob"})
	e.as(pageAna, e.h.removeTag, id, map[string]any{"tag": "finance"})
	assert.ElementsMatch(t, []string{"daily", "from-ana", "from-bob"}, tags())
	source("daily", "finance", "new")
	assert.ElementsMatch(t, []string{"daily", "from-ana", "from-bob", "new"}, tags(), "the next run")

	e.as(pageBob, e.h.addTag, id, map[string]any{"tag": "finance"})
	source("daily", "finance", "new")
	assert.ElementsMatch(t, []string{"daily", "from-ana", "from-bob", "new", "finance"}, tags(), "added again")
}

// A page that puts a tag on and takes it off leaves nobody's word behind, so the asset still goes with its source.
func TestATagPutOnAndTakenOffOnItsOwnIsNobodysWord(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	e.as(pageAna, e.h.addTag, id, map[string]any{"tag": "x"})
	e.as(pageAna, e.h.removeTag, id, map[string]any{"tag": "x"})
	e.as(pageAna, e.h.removeTag, id, map[string]any{"tag": "raw"})
	e.run("new")
	_, err := e.svc.Get(t.Context(), id)
	assert.Error(t, err)
}
