package runs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/search"
)

// indexHeard keeps the ids an outside search index would hold.
type indexHeard struct{ gone []string }

func (h *indexHeard) OnEntityChanged(_ context.Context, _, id string) {
	h.gone = slices.DeleteFunc(h.gone, func(g string) bool { return g == id })
}
func (h *indexHeard) OnEntityDeleted(_ context.Context, _, id string) { h.gone = append(h.gone, id) }

func TestIndex_KeptAssetsStayFindableAndRemovedOnesLeave(t *testing.T) {
	t.Parallel()
	removals := map[string]func(*lossEnv){
		"remove_all": func(e *lossEnv) { e.destroy(t, "user:1") },
		"destroy": func(e *lossEnv) {
			_, err := e.service.DestroyPipeline(context.Background(), "lab")
			require.NoError(t, err)
		},
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			e, ctx := newLossEnv(t), context.Background()
			heard := &indexHeard{}
			e.assets.SetSearchObserver(heard)
			find := search.NewPostgresRepository(e.pool, recorderStub{})
			finds := func(m string) bool {
				query := m[strings.LastIndexByte(m, '/')+1:]
				got, _, _, _, err := find.Search(ctx, search.Filter{Query: query, Types: []search.ResultType{search.ResultTypeAsset}, Limit: 100})
				require.NoError(t, err)
				return slices.ContainsFunc(got, func(r *search.Result) bool { return strings.EqualFold(r.Name, query) })
			}
			s := things([]string{"db/shopstore", "table/invoices", "table/refunds"}, [2]string{"db/shopstore", "table/invoices"}, [2]string{"db/shopstore", "table/refunds"})
			all := []string{at("db/shopstore"), at("table/invoices"), at("table/refunds")}
			e.go_(t, lossRun{pipeline: "other", owner: "schedule:9"}, things([]string{"table/refunds"}))
			e.go_(t, lossRun{owner: "user:1"}, s)
			ids := map[string]string{}
			for _, m := range all {
				require.True(t, finds(m), m)
				a, err := e.assets.GetByMRN(ctx, m)
				require.NoError(t, err)
				ids[m] = a.ID
			}
			for _, full := range []bool{false, true} {
				e.go_(t, lossRun{owner: "user:1", full: full}, sent{})
				for _, m := range all {
					assert.True(t, finds(m), "%s after an empty run", m)
				}
			}
			assert.Empty(t, heard.gone)

			remove(e)
			assert.False(t, finds(all[0]))
			assert.False(t, finds(all[1]))
			assert.True(t, finds(all[2]), "another pipeline still sends it")
			assert.ElementsMatch(t, []string{ids[all[0]], ids[all[1]]}, heard.gone)
			var left int
			require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM search_index WHERE type = 'asset' AND entity_id = ANY($1)`, []string{ids[all[0]], ids[all[1]]}).Scan(&left))
			assert.Zero(t, left)

			e.go_(t, lossRun{owner: "user:1"}, s)
			for _, m := range all {
				assert.True(t, finds(m), "%s sent again", m)
			}
		})
	}
}

// Jira lists no project while Confluence is read, as the Atlassian plugin names it: projects and issues.
func TestEmptyProduct_WhenItsLastProjectIsReallyGone(t *testing.T) {
	t.Parallel()
	parts := []NotReadInput{{Type: "Project", Reason: "Jira listed no projects."}, {Type: "Issue", Reason: "Jira listed no projects."}}
	wiki := func() sent { return things([]string{"space/w", "page/p"}, [2]string{"space/w", "page/p"}) }
	both := func() sent {
		return things([]string{"space/w", "page/p", "project/j", "issue/j1", "issue/j2"}, [2]string{"space/w", "page/p"}, [2]string{"project/j", "issue/j1"}, [2]string{"project/j", "issue/j2"})
	}
	t.Run("never had any", func(t *testing.T) {
		e := newLossEnv(t)
		for range 2 {
			assert.Empty(t, e.go_(t, lossRun{full: true, notRead: parts}, wiki()).Warnings)
		}
	})
	t.Run("a person turns Jira off in the pipeline", func(t *testing.T) {
		e := newLossEnv(t)
		e.go_(t, lossRun{full: true}, both())
		r := e.go_(t, lossRun{full: true, notRead: parts}, wiki())
		assert.Len(t, r.Warnings, 1)
		assert.Len(t, e.here(t, "project/j", "issue/j1", "issue/j2"), 3)
		t.Logf("%q", r.Warnings)

		e.remove(t, "project/j")
		for range 2 {
			r = e.go_(t, lossRun{full: true, notRead: parts}, wiki())
		}
		t.Logf("%q", r.Warnings)
		assert.Len(t, e.here(t, "issue/j1", "issue/j2"), 2, "deleting the project says nothing of its issues, as Jira may only be out of sight")
		r = e.go_(t, lossRun{full: true}, wiki())
		assert.Empty(t, r.Warnings)
		assert.Empty(t, e.here(t, "project/j", "issue/j1", "issue/j2"), "turned off, Jira is not named as unread any more")
	})
	t.Run("a new project comes", func(t *testing.T) {
		e := newLossEnv(t)
		e.go_(t, lossRun{full: true}, both())
		e.go_(t, lossRun{full: true, notRead: parts}, wiki())
		r := e.go_(t, lossRun{full: true}, things([]string{"space/w", "page/p", "project/k"}, [2]string{"space/w", "page/p"}))
		assert.Empty(t, r.Warnings)
		assert.Empty(t, e.here(t, "project/j", "issue/j1", "issue/j2"))
	})
}
