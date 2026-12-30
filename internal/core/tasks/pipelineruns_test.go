package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

// fakeRuns answers like the runs repository: newest first, filtered.
type fakeRuns struct {
	runs  []*plugin.Run
	asked [][]string
}

func (f *fakeRuns) ListRunsWithFilters(_ context.Context, pipelines, statuses []string, limit, _ int) ([]*plugin.Run, int, []string, error) {
	f.asked = append(f.asked, append(append([]string{}, pipelines...), statuses...))
	var out []*plugin.Run
	for _, r := range f.runs {
		if len(statuses) > 0 && string(r.Status) != statuses[0] {
			continue
		}
		if len(pipelines) > 0 && r.PipelineName != pipelines[0] {
			continue
		}
		if len(out) < limit {
			out = append(out, r)
		}
	}
	return out, len(out), nil, nil
}

var runsNow = time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)

func pipelineRunsFor(t *testing.T, perms []string, runs PipelineRuns) *governed {
	t.Helper()
	alice := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000002", Username: "alice", Active: true}
	svc := NewService(Config{}, Deps{
		Access:       newFakeAccess(&fakeUsers{byID: map[string]*user.User{alice.ID: alice}}, &fakeAccounts{}, perms...),
		PipelineRuns: runs,
	})
	return &governed{svc: svc, runAs: RunAs{Type: RunAsUser, ID: alice.ID, Name: "alice"}}
}

func sampleRuns() *fakeRuns {
	done := runsNow.Add(-time.Hour)
	return &fakeRuns{runs: []*plugin.Run{
		{PipelineName: "shop", SourceName: "postgresql", Status: plugin.StatusFailed, StartedAt: runsNow.Add(-2 * time.Hour), CompletedAt: &done, ErrorMessage: "timeout " + strings.Repeat("y", 500)},
		{PipelineName: "events", SourceName: "kafka", Status: plugin.StatusCompleted, StartedAt: runsNow.Add(-3 * time.Hour), Summary: &plugin.RunSummary{AssetsCreated: 4, AssetsUpdated: 9, AssetsDeleted: 1, Warnings: []string{"The login may not list tables."}}, ErrorMessage: "warning only"},
		{PipelineName: "shop", SourceName: "postgresql", Status: plugin.StatusCompleted, StartedAt: runsNow.Add(-30 * time.Hour)},
	}}
}

func TestRecentPipelineRunsKeepsTheWindowAndTheLimit(t *testing.T) {
	g := pipelineRunsFor(t, []string{"ingestion:view"}, sampleRuns())

	page, err := g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Since: runsNow.Add(-24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Runs) != 2 || page.More {
		t.Fatalf("runs in the last day = %+v", page)
	}
	failed, ok := page.Runs[0], page.Runs[1]
	if failed.Status != "failed" || len([]rune(failed.Error)) != 300 || !strings.HasPrefix(failed.Error, "timeout") {
		t.Errorf("a failed run carries its reason, capped: %+v", failed)
	}
	if ok.Warnings != 1 {
		t.Errorf("a completed run says that it left a warning: %+v", ok)
	}
	if ok.Error != "" || ok.AssetsCreated != 4 || ok.AssetsUpdated != 9 || ok.AssetsDeleted != 1 {
		t.Errorf("a completed run carries what it changed and no error: %+v", ok)
	}

	page, err = g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Since: runsNow.Add(-24 * time.Hour), Limit: 1})
	if err != nil || len(page.Runs) != 1 || !page.More {
		t.Errorf("a cut page must say more exist: %+v %v", page, err)
	}
}

func TestRecentPipelineRunsFollowsTheRunsAPIPermission(t *testing.T) {
	runs := sampleRuns()
	g := pipelineRunsFor(t, []string{"assets:view", "assets:query"}, runs)

	_, err := g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Since: runsNow.Add(-24 * time.Hour), Limit: 10})
	var tool *agent.ToolError
	if !errors.As(err, &tool) || !tool.Denied {
		t.Fatalf("a principal without ingestion:view must be refused: %v", err)
	}
	if len(runs.asked) != 0 {
		t.Error("runs were read for a principal who may not see them")
	}
}

func TestRecentPipelineRunsWithoutTheRunServiceSaysSo(t *testing.T) {
	g := pipelineRunsFor(t, []string{"ingestion:view"}, nil)
	_, err := g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Limit: 10})
	if !errors.Is(err, errNoPipelineRuns) {
		t.Errorf("err = %v", err)
	}
}
