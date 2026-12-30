package runs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// onChange does something once, the first time a search index hears of an asset.
type onChange struct {
	id string
	do func()
}

func (o *onChange) OnEntityChanged(_ context.Context, _, id string) {
	if do := o.do; id == o.id && do != nil {
		o.do = nil
		do()
	}
}
func (*onChange) OnEntityDeleted(context.Context, string, string) {}

func TestARunGoesOnWithTheAssetItsOwnWasMergedInto(t *testing.T) {
	t.Parallel()
	described := func(name, what string) CreateAssetInput {
		in := whTable(name)
		in.Description = ptr(what)
		return in
	}
	for name, c := range map[string]struct {
		source  string
		refused bool
	}{
		"a plugin of ours":            {source: "postgresql"},
		"a community plugin, refused": {source: "acme/warehouse", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.svc.(*service).SetCommunityApprovals(approvals{"acme/warehouse": pluginsdk.Permissions{}})
			r := wordsRun{source: c.source, owner: "schedule:1"}
			e.run(r, described("first", "a"), described("old", "a"), described("last", "a"))
			e.run(wordsRun{pipeline: "q", source: "postgresql"}, described("kept", "theirs"))
			old, kept := e.find(*whTable("old").MRN).ID, e.find(*whTable("kept").MRN).ID
			e.assets.SetSearchObserver(&onChange{id: e.find(*whTable("first").MRN).ID, do: func() {
				_, err := e.assets.Merge(context.Background(), old, kept)
				require.NoError(t, err)
			}})

			out := e.run(r, described("first", "b"), described("old", "b"), described("last", "b"))
			failed := map[string]bool{}
			for _, a := range out.Assets {
				failed[a.Name] = a.Error != ""
			}
			assert.Equal(t, map[string]bool{"first": false, "old": c.refused, "last": false}, failed)
			assert.Equal(t, "b", *e.find(*whTable("last").MRN).Description, "the rest of the run")
			said := ""
			contribs, err := e.assets.Contributions(t.Context(), kept)
			require.NoError(t, err)
			for _, w := range contribs {
				if w.Writer == WriterKey("p", c.source, "schedule:1") {
					said = *w.Fields.Description
				}
			}
			assert.Equal(t, !c.refused, said == "b", "what the run says of the asset that is kept")
		})
	}
}

// What a person is still writing over an earlier note, or over a rule's link, when the merge begins is on the asset that is kept too, or they are told it was not saved.
func TestSavingOverAnEarlierWordAsAMergeBegins(t *testing.T) {
	t.Parallel()
	const late = "00000000-0000-0000-0000-00000000aaaa"
	for name, c := range map[string]struct {
		before, again func(e *wordsEnv, id string) error
		held          string
	}{
		"a column note": {
			func(e *wordsEnv, id string) error {
				return e.columns.SetFieldAnnotation(context.Background(), id, assetdetail.FieldAnnotationInput{Path: "total", Description: ptr("first")}, "ana")
			},
			func(e *wordsEnv, id string) error {
				return e.columns.SetFieldAnnotation(context.Background(), id, assetdetail.FieldAnnotationInput{Path: "total", Description: ptr("second"), TermIDs: &[]string{late}}, "ana")
			},
			`SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1 AND description LIKE '%second%'`,
		},
		"a term": {
			func(e *wordsEnv, id string) error {
				return e.assets.AddTerms(context.Background(), id, []string{orderID}, "rule", "")
			},
			func(e *wordsEnv, id string) error {
				return e.assets.AddTerms(context.Background(), id, []string{orderID, late}, "user", anaID)
			},
			`SELECT count(*) FROM asset_terms WHERE asset_id = $1 AND source = 'user' AND glossary_term_id = '` + orderID + `'`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			from, into := e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID
			require.NoError(t, c.before(e, from))
			e.exec(`INSERT INTO glossary_terms (id, name, definition) VALUES ($1, 'Late', 'Late')`, late)
			// The save writes over the earlier word and then stops at this term.
			hold, err := e.db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			_, err = hold.Exec(t.Context(), `SELECT 1 FROM glossary_terms WHERE id = $1 FOR UPDATE`, late)
			require.NoError(t, err)

			merged, saved := make(chan error, 1), make(chan error, 1)
			go func() { saved <- c.again(e, from) }()
			require.True(t, e.blocked(1, 5*time.Second), "the save waits")
			go func() { _, err := e.assets.Merge(context.Background(), from, into); merged <- err }()
			require.True(t, e.blocked(2, 5*time.Second), "the merge waits")
			require.NoError(t, hold.Rollback(t.Context()))
			failed := <-saved
			assert.NoError(t, <-merged)
			assert.False(t, deadlocked(failed))
			assert.True(t, failed != nil || e.count(c.held, into) > 0, "saved without an error and gone")
		})
	}
}
