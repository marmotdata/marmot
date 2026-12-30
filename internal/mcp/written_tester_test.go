package mcp

import (
	"context"
	"regexp"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type testerRecorder struct{}

func (testerRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (testerRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (testerRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (testerRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (testerRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

type testerAna struct{ auth.Principal }

func (testerAna) IsAdmin() bool { return true }

type testerTeams struct {
	TeamService
	real *team.Service
}

func (s testerTeams) GetTeam(context.Context, string) (*Team, error) { return nil, nil }
func (s testerTeams) GetTeamByName(ctx context.Context, name string) (*Team, error) {
	t, err := s.real.GetTeamByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return &Team{ID: t.ID, Name: t.Name}, nil
}
func (s testerTeams) TeamsNamed(ctx context.Context, name string) ([]*Team, error) {
	t, err := s.GetTeamByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return []*Team{t}, nil
}
func (s testerTeams) ListAssetOwners(context.Context, string) ([]Owner, error) { return nil, nil }
func (s testerTeams) AddAssetOwner(ctx context.Context, a, kind, id string) error {
	return s.real.AddAssetOwner(ctx, a, kind, id)
}

// Written by a tester who did not write the change: what a person has an assistant write through the MCP tools goes with the asset and comes back with it.
func TestTester_WhatTheWriteToolsStoreComesBackWithTheAsset(t *testing.T) {
	const ana = "00000000-0000-0000-0000-000000000001"
	preview := regexp.MustCompile(`"preview_id": "([^"]+)"`)
	for word, write := range map[string]func(t *testing.T, tc *ToolContext, m string) *mcpsdk.CallToolResult{
		"update_documentation": func(t *testing.T, tc *ToolContext, m string) *mcpsdk.CallToolResult {
			res, _, err := tc.updateDocumentation(t.Context(), nil, UpdateDocumentationInput{ID: m, Documentation: "Refunds are left out", Confirm: true})
			require.NoError(t, err)
			return res
		},
		"manage_owners": func(t *testing.T, tc *ToolContext, m string) *mcpsdk.CallToolResult {
			res, _, err := tc.manageOwners(t.Context(), nil, ManageOwnersInput{ID: m, Action: "add", OwnerType: "team", Owner: "Finance", Confirm: true})
			require.NoError(t, err)
			return res
		},
		"update_entity term": func(t *testing.T, tc *ToolContext, m string) *mcpsdk.CallToolResult {
			in := UpdateEntityInput{ID: m, AddTerms: []string{"Order"}}
			res, out, err := tc.updateEntity(t.Context(), nil, in)
			require.NoError(t, err)
			require.NotEmpty(t, out.PreviewID, "%s", resultText(t, res))
			in.PreviewID = out.PreviewID
			res, out, err = tc.updateEntity(t.Context(), nil, in)
			require.NoError(t, err)
			require.True(t, out.Applied, "%s", resultText(t, res))
			return res
		},
		"create_knowledge": func(t *testing.T, tc *ToolContext, m string) *mcpsdk.CallToolResult {
			in := CreateKnowledgeInput{Kind: "guide", Title: "Closing the month", Summary: "How finance closes", Writeup: "Read this", AppliesTo: []string{m}}
			res, _, err := tc.createKnowledge(t.Context(), nil, in)
			require.NoError(t, err)
			found := preview.FindStringSubmatch(resultText(t, res))
			require.NotNil(t, found, resultText(t, res))
			in.PreviewID = found[1]
			res, _, err = tc.createKnowledge(t.Context(), nil, in)
			require.NoError(t, err)
			return res
		},
	} {
		t.Run(word, func(t *testing.T) {
			db := pgtest.TempDB(t)
			_, err := db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ('`+ana+`', 'ana', 'Ana')`)
			require.NoError(t, err)
			assets := asset.NewService(asset.NewPostgresRepository(db, testerRecorder{}))
			terms := glossary.NewService(glossary.NewPostgresRepository(db, testerRecorder{}))
			_, err = db.Exec(t.Context(), `INSERT INTO glossary_terms (id, name, definition) VALUES ('00000000-0000-0000-0000-000000000002', 'Order', 'An order')`)
			require.NoError(t, err)
			teams, pages := team.NewService(team.NewPostgresRepository(db)), docs.NewService(docs.NewPostgresRepository(db))
			_, err = teams.CreateTeam(t.Context(), "Finance", "", nil)
			require.NoError(t, err)
			entries := knowledge.NewService(knowledge.NewPostgresRepository(db))
			tc := &ToolContext{assetService: assets, glossaryService: terms, teamService: testerTeams{real: teams}, knowledgeService: entries, docsService: pages,
				notes: notes.New(assets, entries, pages, teams), previewKey: []byte("key"),
				principal: testerAna{auth.NewUserPrincipal(&user.User{ID: ana, Username: "ana", Name: "Ana"})}}
			pipelines := runs.NewService(runs.NewPostgresRepository(db), assets, lineage.NewService(lineage.NewPostgresRepository(db), assets), nil, nil, testerRecorder{})
			run := func(names ...string) {
				r, err := pipelines.StartRun(t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
				require.NoError(t, err)
				var in []runs.CreateAssetInput
				for _, n := range names {
					m := "mrn://asset/table/postgresql/wh.raw." + n
					in = append(in, runs.CreateAssetInput{Name: n, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}})
				}
				_, err = pipelines.ProcessEntities(t.Context(), r.RunID, in, nil, nil, nil, nil, "p", "postgresql")
				require.NoError(t, err)
				require.NoError(t, pipelines.CompleteRun(t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
			}
			const old = "mrn://asset/table/postgresql/wh.raw.old"
			written := func() string {
				var rows string
				require.NoError(t, db.QueryRow(t.Context(), `SELECT concat_ws('|', a.id, a.user_description,
						(SELECT string_agg(team_id::text, ',') FROM asset_owners WHERE asset_id = a.id),
						(SELECT string_agg(glossary_term_id::text || source, ',') FROM asset_terms WHERE asset_id = a.id),
						(SELECT string_agg(entry_id || relation, ',') FROM knowledge_links WHERE target_id = a.id))
					FROM assets a WHERE a.mrn = $1`, old).Scan(&rows))
				return rows
			}
			run("old", "new")
			bare := written()
			res := write(t, tc, old)
			require.False(t, res.IsError, resultText(t, res))
			before := written()
			require.NotEqual(t, bare, before)
			run("new")
			_, err = assets.GetByMRN(t.Context(), old)
			require.ErrorIs(t, err, asset.ErrAssetNotFound, resultText(t, res))
			run("old", "new")
			assert.Equal(t, before, written(), resultText(t, res))
		})
	}
}
