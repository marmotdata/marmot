package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

type oneAsset struct {
	asset.Service
	asset *asset.Asset
}

func (o oneAsset) GetByMRN(context.Context, string) (*asset.Asset, error) { return o.asset, nil }

type runLog struct {
	Repository
	runs []*Run
}

func (r *runLog) InsertRun(_ context.Context, run *Run) error {
	r.runs = append(r.runs, run)
	return nil
}

type edgeCount struct {
	lineage.Service
	edges int
}

func (e *edgeCount) BatchObservedLineage(_ context.Context, edges []lineage.ObservedEdge) error {
	e.edges += len(edges)
	return nil
}

// Runs are not reported against an agent Marmot runs: its asset is public to everyone who may view assets, and its own runs are not.
func TestRunsAreNotReportedAgainstAnAgentMarmotRuns(t *testing.T) {
	own, elsewhere := asset.MarmotAgentMRN("6f1c1c1e-0000-4000-8000-000000000001"), "mrn://asset/agent/langchain/bot"
	for name, c := range map[string]struct {
		mrn     string
		refused bool
	}{"Marmot's": {own, true}, "one elsewhere": {elsewhere, false}} {
		runs, edges := &runLog{}, &edgeCount{}
		s := NewService(runs, oneAsset{asset: &asset.Asset{ID: "a", MRN: &c.mrn}}, edges)
		_, err := s.RecordRun(t.Context(), RunInput{AgentMRN: c.mrn, RunID: "r", StartedAt: time.Now(), Status: "completed",
			MayWriteLineage: true, ObservedAssets: []string{"mrn://asset/table/postgresql/orders"}})
		if refused := errors.Is(err, ErrMarmotAgent) && IsNotFound(err); refused != c.refused || (err != nil) != c.refused {
			t.Errorf("%s: %v", name, err)
		}
		if recorded := len(runs.runs) == 1 && edges.edges == 1; recorded == c.refused || (c.refused && len(runs.runs)+edges.edges > 0) {
			t.Errorf("%s: %d runs and %d edges", name, len(runs.runs), edges.edges)
		}
	}
}
