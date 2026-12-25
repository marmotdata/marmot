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

// While part of the source is unread, a run keeps what it does not find, unless that was in something the run read. Naming a project that is left out, attach-only, says that it was read, so what it held goes too.
func TestWhatAnAssetNamedAttachOnlyHeldGoesWhileAnotherPartIsUnread(t *testing.T) {
	t.Parallel()
	const private, open, secret, plain = "mrn://asset/project/tracker/eng", "mrn://asset/project/tracker/ops", "mrn://asset/issue/tracker/eng-1", "mrn://asset/issue/tracker/ops-1"
	in := func(m, kind, title string) CreateAssetInput {
		return CreateAssetInput{Name: title, MRN: &m, Type: kind, Providers: []string{"Tracker"}}
	}
	db := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(db, recorderStub{}))
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(db))
	s := NewService(NewPostgresRepository(db), assets, lineage.NewService(lineage.NewPostgresRepository(db), assets), nil, docs, recorderStub{})
	run := func(sent []CreateAssetInput, links []LineageInput, unread ...NotReadInput) {
		r, err := s.StartRun(t.Context(), "tracker", "tracker", "tester", plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = s.ProcessEntities(ReadInFull(t.Context()), r.RunID, sent, links, nil, nil, nil, "tracker", "tracker", unread...)
		require.NoError(t, err)
		require.NoError(t, s.CompleteRun(t.Context(), r.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	}
	run([]CreateAssetInput{in(private, "Project", "Eng"), in(open, "Project", "Ops"), in(secret, "Issue", "Eng 1"), in(plain, "Issue", "Ops 1")},
		[]LineageInput{{Source: private, Target: secret, Type: "CONTAINS"}, {Source: open, Target: plain, Type: "CONTAINS"}})

	stub := in(private, "Project", "")
	stub.AttachOnly = true
	run([]CreateAssetInput{in(open, "Project", "Ops"), stub}, nil, NotReadInput{Under: open, Type: "Issue", Reason: "The issues of some projects could not be listed."})
	left, err := assets.GetByMRNs(t.Context(), []string{private, open, secret, plain})
	require.NoError(t, err)
	assert.NotContains(t, left, private)
	assert.NotContains(t, left, secret)
	assert.Contains(t, left, open)
	assert.Contains(t, left, plain, "what was in the unread part stays")
}

// tracked gives a function that runs one pipeline, reading everything but the parts it names, and what the last run recorded can be listed from.
func tracked(t *testing.T) (run func(sent []CreateAssetInput, links []LineageInput, unread ...NotReadInput), assets asset.Service, recorded func() []string) {
	t.Helper()
	db := pgtest.TempDB(t)
	assets = asset.NewService(asset.NewPostgresRepository(db, recorderStub{}))
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(db))
	s := NewService(NewPostgresRepository(db), assets, lineage.NewService(lineage.NewPostgresRepository(db), assets), nil, docs, recorderStub{})
	last := ""
	run = func(sent []CreateAssetInput, links []LineageInput, unread ...NotReadInput) {
		r, err := s.StartRun(t.Context(), "p", "p", "tester", plugin.RawPluginConfig{})
		require.NoError(t, err)
		last = r.ID
		_, err = s.ProcessEntities(ReadInFull(t.Context()), r.RunID, sent, links, nil, nil, nil, "p", "p", unread...)
		require.NoError(t, err)
		require.NoError(t, s.CompleteRun(t.Context(), r.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	}
	recorded = func() (out []string) {
		entities, _, err := s.ListRunEntities(t.Context(), last, "asset", "", 100, 0)
		require.NoError(t, err)
		for _, e := range entities {
			out = append(out, e.EntityMRN)
		}
		return out
	}
	return run, assets, recorded
}

func trackedAsset(m, kind, title string) CreateAssetInput {
	return CreateAssetInput{Name: title, MRN: &m, Type: kind, Providers: []string{"X"}, AttachOnly: title == ""}
}

// The run stopped at a limit before it came to folder b, which holds the folder r that is left out and named. What r held goes with it, though b is not sent. When r is itself what holds the unread part, what it held stays.
func TestWhatAFolderNamedAttachOnlyHeldGoesThoughWhatHeldItIsUnread(t *testing.T) {
	t.Parallel()
	const a, x, b, r, secret = "mrn://asset/folder/dropbox/a", "mrn://asset/folder/dropbox/a1", "mrn://asset/folder/dropbox/b", "mrn://asset/folder/dropbox/r", "mrn://asset/file/dropbox/secret"
	for name, tc := range map[string]struct {
		under string
		stays bool
	}{"another part unread": {x, false}, "it holds the unread part": {r, true}} {
		t.Run(name, func(t *testing.T) {
			run, assets, _ := tracked(t)
			run([]CreateAssetInput{trackedAsset(a, "Folder", "A"), trackedAsset(x, "Folder", "A1"), trackedAsset(b, "Folder", "B"), trackedAsset(r, "Folder", "R"), trackedAsset(secret, "File", "Secret")},
				[]LineageInput{{Source: a, Target: x, Type: "CONTAINS"}, {Source: b, Target: r, Type: "CONTAINS"}, {Source: r, Target: secret, Type: "CONTAINS"}})
			const why = "The limit was reached before everything was read."
			run([]CreateAssetInput{trackedAsset(a, "Folder", "A"), trackedAsset(x, "Folder", "A1"), trackedAsset(r, "Folder", "")},
				[]LineageInput{{Source: a, Target: x, Type: "CONTAINS"}},
				NotReadInput{Under: tc.under, Type: "Folder", Reason: why}, NotReadInput{Under: tc.under, Type: "File", Reason: why})
			left, err := assets.GetByMRNs(t.Context(), []string{r, secret})
			require.NoError(t, err)
			assert.NotContains(t, left, r)
			assert.Equal(t, tc.stays, left[secret] != nil)
		})
	}
}

// An MRN can hold what the asset is called.
func TestAnAssetNamedAttachOnlyThatThePipelineNeverHadIsNotRecorded(t *testing.T) {
	t.Parallel()
	const ops, had, never, titled = "mrn://asset/project/jira/ops", "mrn://asset/project/jira/had", "mrn://asset/project/jira/never", "mrn://asset/project/jira/titled"
	run, _, recorded := tracked(t)
	run([]CreateAssetInput{trackedAsset(ops, "Project", "Ops"), trackedAsset(had, "Project", "Had")}, nil)
	addition := trackedAsset(titled, "Project", "Titled")
	addition.AttachOnly = true
	run([]CreateAssetInput{trackedAsset(ops, "Project", "Ops"), trackedAsset(had, "Project", ""), trackedAsset(never, "Project", ""), addition}, nil)
	assert.NotContains(t, recorded(), never)
	assert.Contains(t, recorded(), had, "a run says what it removed")
	assert.Contains(t, recorded(), titled, "an addition that waits for its asset is still reported")
}
