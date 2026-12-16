package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/agent"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

const (
	agentMRN = "mrn://asset/agent/claudeagent/helper"
	tableMRN = "mrn://asset/table/postgresql/orders"
)

type fakeRuns struct{ inserted []*agent.Run }

func (f *fakeRuns) InsertRun(_ context.Context, r *agent.Run) error {
	f.inserted = append(f.inserted, r)
	return nil
}
func (f *fakeRuns) GetByAgentRunID(context.Context, string, string) (*agent.Run, error) {
	return nil, agent.ErrRunNotFound
}
func (f *fakeRuns) ListRuns(context.Context, string, time.Time, int) ([]*agent.Run, error) {
	return nil, nil
}
func (f *fakeRuns) BucketRuns(context.Context, string, time.Time) ([]agent.Bucket, error) {
	return nil, nil
}
func (f *fakeRuns) Stats(context.Context, string, time.Time) (*agent.Stats, error) {
	return &agent.Stats{}, nil
}

type fakeAssets struct{ asset.Service }

func (fakeAssets) GetByMRN(_ context.Context, mrn string) (*asset.Asset, error) {
	if mrn != agentMRN {
		return nil, asset.ErrAssetNotFound
	}
	m := mrn
	return &asset.Asset{ID: "11111111-1111-1111-1111-111111111111", MRN: &m, Type: "Agent"}, nil
}

type fakeLineage struct {
	lineage.Service
	edges []lineage.ObservedEdge
}

func (f *fakeLineage) BatchObservedLineage(_ context.Context, edges []lineage.ObservedEdge) error {
	f.edges = append(f.edges, edges...)
	return nil
}

func postRun(t *testing.T, p auth.Principal) (*httptest.ResponseRecorder, *fakeRuns, *fakeLineage) {
	t.Helper()
	runs, lin := &fakeRuns{}, &fakeLineage{}
	h := &Handler{agentService: agent.NewService(runs, fakeAssets{}, lin)}
	body, _ := json.Marshal(RecordRunRequest{
		AgentMRN:       agentMRN,
		RunID:          "run-1",
		StartedAt:      time.Now().Add(-time.Minute),
		Status:         "success",
		ToolCalls:      []ToolCallPayload{{ToolName: "fetch", TargetMRN: tableMRN, StartedAt: time.Now(), Status: "success"}},
		ObservedAssets: []string{"mrn://asset/table/postgresql/customers"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/runs", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p))
	w := httptest.NewRecorder()
	h.recordRun(w, req)
	return w, runs, lin
}

func TestRecordRunWithoutAssetManageKeepsRunButAddsNoLineage(t *testing.T) {
	p := auth.NewServiceAccountPrincipal("sa-1", "telemetry-only", []string{"agent-telemetry"}, []string{"agents:emit"})
	w, runs, lin := postRun(t, p)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
	}
	if len(runs.inserted) != 1 || len(runs.inserted[0].ToolCalls) != 1 || runs.inserted[0].ToolCalls[0].TargetMRN != tableMRN {
		t.Fatalf("run and its tool calls should still be recorded, got %+v", runs.inserted)
	}
	if len(lin.edges) != 0 {
		t.Fatalf("a caller that cannot write lineage directly added %d edges: %+v", len(lin.edges), lin.edges)
	}
}

func TestRecordRunWithAssetManageAddsObservedLineage(t *testing.T) {
	p := auth.NewServiceAccountPrincipal("sa-2", "agent-sdk", []string{"agent-sdk"}, []string{"agents:emit", "assets:manage"})
	w, _, lin := postRun(t, p)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
	}
	if len(lin.edges) != 2 {
		t.Fatalf("edges = %+v, want one per tool call target and observed asset", lin.edges)
	}
	for _, e := range lin.edges {
		if e.Target != agentMRN || e.Type != agent.EdgeTypeAgentLookup {
			t.Fatalf("unexpected edge %+v", e)
		}
	}
}
