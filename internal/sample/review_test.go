package sample

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/plugin"
)

func plugged(p plugin.Source) {
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID, Name: "PostgreSQL", ConfigSpec: []pluginsdk.ConfigField{{Name: "password", Sensitive: true}}}, p)
}

// point tries to save the sample's pipeline with some of its config changed, as the form for a pipeline does, and expects to be refused.
func point(t *testing.T, s *Sample, change map[string]any) {
	t.Helper()
	ctx := context.Background()
	r, err := s.read(ctx)
	require.NoError(t, err)
	p, err := s.Pipelines.GetSchedule(ctx, r.Pipeline)
	require.NoError(t, err)
	was := maps.Clone(p.Config)
	maps.Copy(p.Config, change)
	_, err = s.Pipelines.UpdateSchedule(ctx, p.ID, p.Name, p.PluginID, p.Config, p.CronExpression, p.Enabled, p.Queryable, p.IngestOnQuery)
	require.ErrorIs(t, err, runs.ErrSampleSchedule)
	p, err = s.Pipelines.GetSchedule(ctx, r.Pipeline)
	require.NoError(t, err)
	require.Equal(t, was, p.Config)
}

// The sample's pipeline never reads anything but the sample, so what it finds can all go with the sample.
func TestThePipelineCannotBePointedElsewhere(t *testing.T) {
	s, _ := marmot(t)
	require.NoError(t, s.Load(context.Background(), "admin"))
	point(t, s, map[string]any{"host": "db.example.org", "query_database": "shop", "filter": nil})
	point(t, s, map[string]any{"port": s.Server.Port + 1, "query_database": "shop", "filter": nil})
}

// One of the sample's tables merged into a table that someone made themselves: what is left is theirs.
func TestTheirTableStaysAfterASampleTableIsMergedIntoIt(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "admin"))
	name, at, text, me := "screenings", "mrn://asset/table/mysql/ours.screenings", "Ours.", named(t, s.DB, "users", "Admin User")
	sample := named(t, s.DB, "assets", "screenings")
	theirs, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, CreatedBy: "admin"})
	require.NoError(t, err)
	_, err = s.Docs.CreatePage(ctx, docs.EntityTypeAsset, at, docs.CreatePageInput{Title: "Our note", Content: &text}, &me)
	require.NoError(t, err)
	_, err = s.Assets.Merge(ctx, sample, theirs.ID)
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	t.Log("what the confirmation says:", st.Ties)
	require.NoError(t, s.Remove(ctx, "admin"))
	assert.Equal(t, 1, count(t, s.DB, "assets"), "their table")
	assert.Equal(t, 1, count(t, s.DB, "doc_pages"), "their note")
}

// People who joined one of the sample's teams lose it with the sample, so the confirmation has to name it.
func TestATeamThatPeopleJoinedIsNamed(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "admin"))
	require.NoError(t, s.Teams.AddMember(ctx, named(t, s.DB, "teams", "Box Office"), named(t, s.DB, "users", "Admin User"), team.RoleMember))
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, []Tie{{Kind: "team", Name: "Box Office", Stays: true}}, st.Ties)
	require.NoError(t, s.Remove(ctx, "admin"))
	require.Equal(t, 1, count(t, s.DB, "teams"))
}

// A team made by a service account has nobody noted as its maker. One of the same name as the sample's makes the load fail, which must not take it away.
func TestAFailedLoadKeepsATeamMadeMeanwhile(t *testing.T) {
	ctx := context.Background()
	s, was := marmot(t)
	plugged(meanwhile{reader: was, do: func() {
		_, err := s.Teams.CreateTeam(ctx, "Box Office", "Made by Terraform.", nil)
		assert.NoError(t, err)
	}})
	require.Error(t, s.Load(ctx, "admin"))
	require.Equal(t, 1, count(t, s.DB, "teams WHERE name = 'Box Office'"))
}

// meanwhile does something else while the sample's pipeline runs.
type meanwhile struct {
	*reader
	do func()
}

func (p meanwhile) Discover(ctx context.Context, c plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	p.do()
	return p.reader.Discover(ctx, c)
}

// However many loads and removals are asked for at once, one at a time is done and nothing is left over. This one passes.
func TestLoadsAndRemovalsAtOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	var wg sync.WaitGroup
	for i, stop := 0, time.Now().Add(6*time.Second); i < 6; i++ {
		do := s.Load
		if i%2 == 0 {
			do = s.Remove
		}
		wg.Go(func() {
			for time.Now().Before(stop) {
				if err := do(ctx, "admin"); err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrAbsent) && !errors.Is(err, ErrLoaded) {
					t.Error(err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
	wg.Wait()
	if err := s.Remove(ctx, "admin"); err != nil {
		require.ErrorIs(t, err, ErrAbsent)
	}
	require.Equal(t, empty, tables(t, s.DB))
}
