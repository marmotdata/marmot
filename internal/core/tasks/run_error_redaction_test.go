package tasks

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/plugin"
)

// connectionFailure is a run that failed naming where it connects, as a driver's error does.
func connectionFailure() *plugin.Run {
	return &plugin.Run{
		PipelineName: "shop",
		SourceName:   "postgresql",
		Status:       plugin.StatusFailed,
		StartedAt:    runsNow.Add(-time.Hour),
		Config:       plugin.RawPluginConfig{"host": "db-internal.corp.example", "port": float64(5433), "user": "etl_reader"},
		ErrorMessage: `failed to connect to host=db-internal.corp.example user=etl_reader database=shop: dial tcp 10.20.30.40:5433: connect: connection refused`,
	}
}

var connectionDetails = []string{"db-internal.corp.example", "etl_reader", "10.20.30.40", "5433"}

// The runs API strips connection detail from run errors for callers who may view ingestion but not manage it; a task acting for such a principal must not read it either, since task results travel further than the runs page.
func TestRecentPipelineRunsRedactsConnectionDetailWithoutIngestionManage(t *testing.T) {
	g := pipelineRunsFor(t, []string{"ingestion:view"}, &fakeRuns{runs: []*plugin.Run{connectionFailure()}})
	page, err := g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Since: runsNow.Add(-24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Runs) != 1 || page.Runs[0].Error == "" {
		t.Fatalf("runs = %+v", page)
	}
	for _, detail := range connectionDetails {
		if strings.Contains(page.Runs[0].Error, detail) {
			t.Errorf("a viewer's task read %q in a run error: %q", detail, page.Runs[0].Error)
		}
	}
	if !strings.Contains(page.Runs[0].Error, "connection refused") {
		t.Errorf("the reason should survive redaction: %q", page.Runs[0].Error)
	}

	g = pipelineRunsFor(t, []string{"ingestion:view", "ingestion:manage"}, &fakeRuns{runs: []*plugin.Run{connectionFailure()}})
	page, err = g.RecentPipelineRuns(t.Context(), agent.PipelineRunSearch{Since: runsNow.Add(-24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.Runs[0].Error, "db-internal.corp.example") {
		t.Errorf("a principal that manages ingestion reads the run error as the runs API shows it: %q", page.Runs[0].Error)
	}
}

// An agent that starts once a pipeline has loaded has to know that part of the source was not read, but not in words that others wrote.
func TestIngestionEventSaysHowManyWarningsTheRunLeft(t *testing.T) {
	svc := NewService(Config{}, Deps{})
	svc.IngestionFinished(t.Context(), &plugin.Run{PipelineName: "shop", SourceName: "postgresql", Status: plugin.StatusCompleted, Summary: &plugin.RunSummary{Warnings: []string{"The login may not list tables."}}})
	in := <-svc.events.queue
	raw, _ := json.Marshal(triggerDetail{Events: []CatalogEvent{*in.catalog}})
	seen := (&Service{}).visibleEvents(t.Context(), identityWith(asUser(person("alice")), "ingestion:view"), raw)
	told := triggerContext(seen, false)
	if !strings.Contains(told, `"result":"succeeded","warnings":1`) || strings.Contains(told, "may not list") {
		t.Errorf("the run is told %s", told)
	}
}

// A failed run's event carries its error to tasks triggered by it, so the detail follows the same rule as the runs API for the run-as principal.
func TestIngestionEventDetailIsRedactedWithoutIngestionManage(t *testing.T) {
	svc := NewService(Config{}, Deps{})
	run := connectionFailure()
	original := run.ErrorMessage
	svc.IngestionFinished(t.Context(), run)
	var published *CatalogEvent
	select {
	case in := <-svc.events.queue:
		published = in.catalog
	default:
		t.Fatal("no event published")
	}
	if run.ErrorMessage != original || run.Config["host"] != "db-internal.corp.example" {
		t.Errorf("publishing the event changed the run: %+v", run)
	}
	raw, _ := json.Marshal(triggerDetail{Events: []CatalogEvent{*published}})

	s := &Service{}
	viewer := s.visibleEvents(t.Context(), identityWith(asUser(person("alice")), "ingestion:view"), raw)
	if len(viewer.Events) != 1 {
		t.Fatalf("viewer events = %+v", viewer)
	}
	out, _ := json.Marshal(viewer)
	for _, detail := range connectionDetails {
		if strings.Contains(string(out), detail) {
			t.Errorf("a viewer's task read %q in an ingestion event: %s", detail, out)
		}
	}
	if !strings.Contains(viewer.Events[0].Detail, "connection refused") {
		t.Errorf("the reason should survive redaction: %q", viewer.Events[0].Detail)
	}

	manager := s.visibleEvents(t.Context(), identityWith(asUser(person("alice")), "ingestion:view", "ingestion:manage"), raw)
	if len(manager.Events) != 1 || !strings.Contains(manager.Events[0].Detail, "db-internal.corp.example") {
		t.Errorf("a principal that manages ingestion reads the full detail: %+v", manager)
	}
}
