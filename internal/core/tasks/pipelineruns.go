package tasks

import (
	"context"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/plugin"
)

// maxRunsScanned bounds how many of the newest runs are read to find those in the agent's window: the runs API's own page limit.
const maxRunsScanned = 200

var errNoPipelineRuns = &agent.ToolError{From: agent.FromCatalog, Message: "Pipeline runs cannot be read on this instance. Work from the catalog and the data."}

// RecentPipelineRuns lists the ingestion runs that started in the window, newest first. Who may see them is decided as the runs API decides it: a principal that may view ingestion sees every run, and anything less sees none, told as a refusal so the agent does not read an empty list as "nothing failed". Errors lose their connection detail unless the principal also manages ingestion, as in the runs API.
func (g *governed) RecentPipelineRuns(ctx context.Context, in agent.PipelineRunSearch) (*agent.PipelineRunPage, error) {
	if g.svc.runs == nil {
		return nil, errNoPipelineRuns
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	if !id.Can("ingestion", "view") {
		return nil, &agent.ToolError{Denied: true, From: agent.FromCatalog, Message: "The principal this task runs as may not see pipeline runs."}
	}
	var pipelines, statuses []string
	if in.Pipeline != "" {
		pipelines = []string{in.Pipeline}
	}
	if in.Status != "" {
		statuses = []string{in.Status}
	}
	runs, _, _, err := g.svc.runs.ListRunsWithFilters(ctx, pipelines, statuses, maxRunsScanned, 0)
	if err != nil {
		return nil, fmt.Errorf("listing pipeline runs: %w", err)
	}
	page := &agent.PipelineRunPage{Runs: []agent.PipelineRun{}}
	var failures []string
	// Newest first, so the first run older than the window ends it
	for _, r := range runs {
		if r.StartedAt.Before(in.Since) {
			break
		}
		if len(page.Runs) == in.Limit {
			page.More = true
			break
		}
		out := agent.PipelineRun{
			Pipeline:   r.PipelineName,
			Source:     r.SourceName,
			Status:     string(r.Status),
			StartedAt:  r.StartedAt.UTC(),
			FinishedAt: r.CompletedAt,
		}
		if r.Summary != nil {
			out.AssetsCreated, out.AssetsUpdated, out.AssetsDeleted = r.Summary.AssetsCreated, r.Summary.AssetsUpdated, r.Summary.AssetsDeleted
			out.Warnings = len(r.Summary.Warnings)
		}
		if r.Status == "failed" {
			out.Error = truncate(runErrorFor(id, r), 300)
			if out.Error != "" {
				failures = append(failures, r.PipelineName)
			}
		}
		page.Runs = append(page.Runs, out)
	}
	if len(failures) > 0 {
		g.recordRead(runRead{Failures: failures})
	}
	return page, nil
}

// runErrorFor is a run's error as the runs API shows it to the principal: whole with ingestion:manage at the root, otherwise without the hosts, ports and connection settings it names.
func runErrorFor(id Identity, r *plugin.Run) string {
	if id.Can("ingestion", "manage") {
		return r.ErrorMessage
	}
	return viewerRunError(r)
}

// viewerRunError is a run's error with its connection detail taken out, from a copy so the caller's run is left as it was.
func viewerRunError(r *plugin.Run) string {
	viewer := *r
	runs.RedactRunForViewer(&viewer)
	return viewer.ErrorMessage
}
