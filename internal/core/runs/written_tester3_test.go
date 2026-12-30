package runs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The third round, by the same tester: edits stored under a person's own API writer, and rewriting an asset again when others write to it.

const anaWrites = "api:user:" + anaID

// pageTags saves a whole list of tags as the asset page does, with PUT /assets/{id}.
func (e *wordsEnv) pageTags(id string, tags ...string) {
	e.t.Helper()
	_, err := e.assets.Contribute(e.t.Context(), id, anaWrites, asset.RoleManual, asset.ContributionFields{Tags: tags}, false)
	require.NoError(e.t, err)
}

func taggedTable(name string, tags ...string) CreateAssetInput {
	in := whTable(name)
	in.Tags = tags
	return in
}

func TestTester3_ACommunityPluginGetsAnAssetTaggedOnItsPageBack(t *testing.T) {
	t.Parallel()
	const source = "acme/warehouse"
	acme := wordsRun{source: source, owner: "schedule:1"}
	for _, kept := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept %v", kept), func(t *testing.T) {
			e := newWordsEnv(t)
			e.svc.(*service).SetCommunityApprovals(approvals{source: pluginsdk.Permissions{}})
			e.run(acme, taggedTable("a", "raw"), whTable("b"))
			e.pageTags(e.find(*whTable("a").MRN).ID, "raw", "month-end")
			if kept {
				e.run(acme, whTable("b"))
			}
			changed := taggedTable("a", "raw")
			changed.Description = ptr("changed")
			for _, r := range e.run(acme, changed, whTable("b")).Assets {
				assert.Empty(t, r.Error, "a tag a person added on the page shuts the plugin out of its own asset")
			}
		})
	}
}

// The page sends the source's tags with a person's, so a tag put on and taken off leaves only the source's.
func TestTester3_SourcesTagsThePageSentAreNobodysWords(t *testing.T) {
	t.Parallel()
	onAndOff := func(e *wordsEnv, id string, sources ...string) {
		e.pageTags(id, append(sources, "x")...)
		e.pageTags(id, sources...)
	}
	t.Run("two sources with a tag each", func(t *testing.T) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, taggedTable("old", "raw"), whTable("new"))
		e.run(wordsRun{pipeline: "q"}, taggedTable("old", "gold"), whTable("new"))
		onAndOff(e, e.find(*whTable("old").MRN).ID, "raw", "gold")
		e.run(wordsRun{}, whTable("new"))
		gone := e.run(wordsRun{pipeline: "q"}, whTable("new"))
		assert.Nil(t, e.find(*whTable("old").MRN), "kept for ever for a tag a source sent")
		assert.Zero(t, keptWarnings(gone))
	})
	t.Run("a source that renames its tag", func(t *testing.T) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, taggedTable("old", "raw"), whTable("new"))
		onAndOff(e, e.find(*whTable("old").MRN).ID, "raw")
		e.run(wordsRun{}, taggedTable("old", "staged"), whTable("new"))
		e.run(wordsRun{}, whTable("new"))
		assert.Nil(t, e.find(*whTable("old").MRN), "kept for ever for a tag a source sent")
	})
	t.Run("a merge", func(t *testing.T) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, taggedTable("old", "raw"), taggedTable("new", "staged"), whTable("stays"))
		from, into := e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID
		onAndOff(e, from, "raw")
		_, err := e.assets.Merge(t.Context(), from, into)
		require.NoError(t, err)
		e.run(wordsRun{}, whTable("stays"))
		assert.Nil(t, e.find(*whTable("new").MRN), "kept for ever for a tag a source sent")
	})
}

func TestTester3_AMergeOfTwoKeptAssetsKeepsBothPeoplesWords(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, taggedTable("one", "raw"), taggedTable("two", "raw"), whTable("stays"))
	one, two := e.describe(*whTable("one").MRN), e.describe(*whTable("two").MRN)
	e.pageTags(one, "raw", "from-one")
	e.pageTags(two, "raw", "from-two")
	keptByWordsAlone(t, e.db, e.assets, *whTable("one").MRN, *whTable("two").MRN)
	merged, err := e.assets.Merge(t.Context(), one, two)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"raw", "from-one", "from-two"}, merged.Tags)
	assert.Equal(t, "7", merged.Metadata["rows"])

	// Its pipeline sends the one it became again, and stops again.
	e.run(wordsRun{}, taggedTable("two", "raw"), whTable("stays"))
	keptByWordsAlone(t, e.db, e.assets, *whTable("two").MRN)
	a := e.find(*whTable("two").MRN)
	require.NotNil(t, a)
	assert.ElementsMatch(t, []string{"raw", "from-one", "from-two"}, a.Tags)
	assert.Contains(t, *a.UserDescription, "Refunds are left out")
}

func TestTester3_AMergeKeepsWhatOnePersonWroteInOtherFields(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	from, into := e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID
	_, err := e.assets.Contribute(t.Context(), from, anaWrites, asset.RoleManual, asset.ContributionFields{Metadata: map[string]any{"contact": "finance"}}, false)
	require.NoError(t, err)
	e.pageTags(into, "month-end")
	merged, err := e.assets.Merge(t.Context(), from, into)
	require.NoError(t, err)
	assert.Equal(t, "finance", merged.Metadata["contact"], "the same person had tagged the other asset, and that drops the rest")
}

// atOnce runs each of these on n assets, all at the same moment for one asset, and counts the assets left as check wants them.
func (e *wordsEnv) atOnce(n int, check string, do ...func(id string) error) (good int) {
	e.t.Helper()
	var all []CreateAssetInput
	for i := range n {
		all = append(all, taggedTable(fmt.Sprintf("t%d", i), "raw"))
	}
	e.run(wordsRun{}, all...)
	for _, in := range all {
		id := e.find(*in.MRN).ID
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, len(do))
		for i, f := range do {
			wg.Go(func() { <-start; errs[i] = f(id) })
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			require.NoError(e.t, err)
		}
		good += e.count(`SELECT count(*) FROM assets WHERE id = $1 AND `+check, id)
	}
	return good
}

func (e *wordsEnv) contributes(writer string, fields asset.ContributionFields) func(string) error {
	return func(id string) error {
		_, err := e.assets.Contribute(context.Background(), id, writer, asset.RoleManual, fields, true)
		return err
	}
}

func (e *wordsEnv) describes(id string) error {
	_, err := e.assets.Update(context.Background(), id, asset.UpdateInput{UserDescription: ptr("mine")})
	return err
}

func (e *wordsEnv) tags(tag string) func(string) error {
	return func(id string) error {
		_, err := e.assets.AddTag(context.Background(), id, tag)
		return err
	}
}

func TestTester3_WritersAtOnceAreAllSeen(t *testing.T) {
	t.Parallel()
	const n = 60
	t.Run("eight writers", func(t *testing.T) {
		e := newWordsEnv(t)
		var do []func(string) error
		var want []string
		for i := range 8 {
			tag := fmt.Sprintf("w%d", i)
			want = append(want, tag)
			do = append(do, e.contributes(fmt.Sprintf("api:user:%d", i), asset.ContributionFields{Tags: []string{tag}}))
		}
		assert.Equal(t, n, e.atOnce(n, `tags @> '{`+strings.Join(want, ",")+`}'`, do...))
	})
	t.Run("a description and a tag", func(t *testing.T) {
		e := newWordsEnv(t)
		assert.Equal(t, n, e.atOnce(n, `user_description = 'mine' AND tags @> '{month-end}'`, e.describes, e.tags("month-end")), "both were saved without an error")
	})
	t.Run("a description and a pipeline", func(t *testing.T) {
		e := newWordsEnv(t)
		sent := asset.ContributionFields{Name: ptr("new name"), Type: "Table", Metadata: map[string]any{"rows": "8"}}
		assert.Equal(t, n, e.atOnce(n, `user_description = 'mine' AND metadata->>'rows' = '8'`, e.describes, e.contributes(WriterKey("p", "postgresql", ""), sent)), "the pipeline's change is written over, and it sends nothing new until the source changes")
	})
	t.Run("two people's tags", func(t *testing.T) {
		e := newWordsEnv(t)
		assert.Equal(t, n, e.atOnce(n, `tags @> '{one,two}'`, e.tags("one"), e.tags("two")), "both were saved without an error")
	})
}
