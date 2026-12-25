package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plugin that leaves out the only page of a section names the page, attach-only and by its MRN alone, so that it goes with its text although a section sent empty keeps what it held.
func TestAnAssetNamedAttachOnlyLeavesTheContainerThatWasSentEmpty(t *testing.T) {
	t.Parallel()
	const section, page, name = "mrn://asset/section/wiki/ops", "mrn://asset/page/wiki/ops.1", "Quarterly zebra plans"
	in := func(m, kind, title string) CreateAssetInput {
		return CreateAssetInput{Name: title, MRN: &m, Type: kind, Providers: []string{"Wiki"}}
	}
	for title, named := range map[string]bool{"named": true, "not named": false} {
		t.Run(title, func(t *testing.T) {
			db := pgtest.TempDB(t)
			assets := asset.NewService(asset.NewPostgresRepository(db, recorderStub{}))
			docs := assetdocs.NewService(assetdocs.NewPostgresRepository(db))
			s := NewService(NewPostgresRepository(db), assets, lineage.NewService(lineage.NewPostgresRepository(db), assets), nil, docs, recorderStub{})
			run := func(sent []CreateAssetInput, links []LineageInput, texts []DocumentationInput) {
				r, err := s.StartRun(t.Context(), "wiki", "wiki", "tester", plugin.RawPluginConfig{})
				require.NoError(t, err)
				_, err = s.ProcessEntities(t.Context(), r.RunID, sent, links, texts, nil, nil, "wiki", "wiki")
				require.NoError(t, err)
				require.NoError(t, s.CompleteRun(t.Context(), r.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
			}
			count := func(query string) (n int) {
				require.NoError(t, db.QueryRow(t.Context(), query).Scan(&n))
				return n
			}
			held := `SELECT count(*) FROM assets WHERE name LIKE '%zebra%'`
			text := `SELECT count(*) FROM documentation WHERE content LIKE '%giraffe%'`
			index := `SELECT count(*) FROM search_index WHERE name LIKE '%zebra%'`

			run([]CreateAssetInput{in(section, "Section", "Ops"), in(page, "Page", name)},
				[]LineageInput{{Source: section, Target: page, Type: "CONTAINS"}},
				[]DocumentationInput{{AssetMRN: page, Type: "Wiki", Content: "Buy a giraffe"}})
			require.Equal(t, []int{1, 1, 1}, []int{count(held), count(text), count(index)})

			sent := []CreateAssetInput{in(section, "Section", "Ops")}
			want := []int{1, 1, 1}
			if named {
				stub := in(page, "Page", "")
				stub.AttachOnly = true
				sent, want = append(sent, stub), []int{0, 0, 0}
			}
			run(sent, nil, nil)
			assert.Equal(t, want, []int{count(held), count(text), count(index)})
		})
	}
}
