//go:build e2e

package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests check the harness against a fake Marmot API, so they need no stack: GOWORK=off go test -tags e2e ./harness/

// recorder is a testing.TB that keeps what an assertion reports instead of failing the test that runs it.
type recorder struct {
	testing.TB
	errs []string
	logs []string
}

type fatal struct{}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	panic(fatal{})
}

func (r *recorder) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// fakeAPI serves the run entity and MRN lookups the run assertions make.
type fakeAPI struct {
	entities map[string][]RunEntity
	assets   map[string]bool
}

func (f *fakeAPI) client(t *testing.T) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/mrn/resolve":
			if m := r.URL.Query().Get("mrn"); f.assets[m] {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "id-" + m})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/api/v1/ingestion/runs/") && strings.HasSuffix(r.URL.Path, "/entities"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/ingestion/runs/"), "/entities")
			_ = json.NewEncoder(w).Encode(map[string]any{"entities": f.entities[id], "total": len(f.entities[id])})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &Client{T: &Target{URL: srv.URL, APIKey: "test"}, http: srv.Client()}
}

func record(fn func(t testing.TB)) *recorder {
	r := &recorder{}
	func() {
		defer func() {
			if v := recover(); v != nil {
				if _, ok := v.(fatal); !ok {
					panic(v)
				}
			}
		}()
		fn(r)
	}()
	return r
}

const (
	assetA    = "mrn://asset/table/test@z/a"
	assetB    = "mrn://asset/table/test@z/b"
	uncatalog = "mrn://asset/table/other/nowhere"
)

func TestRunAssertionsAcceptADeclaredUnresolvedEdge(t *testing.T) {
	waiting := RunEntity{EntityType: "lineage", EntityMRN: lineageEntityKey("FEEDS", assetA, uncatalog), Status: "waiting"}
	f := &fakeAPI{
		assets: map[string]bool{assetA: true},
		entities: map[string][]RunEntity{
			"r1": {{EntityType: "asset", EntityMRN: assetA, Status: "created"}, waiting},
			"r2": {{EntityType: "asset", EntityMRN: assetA, Status: "unchanged"}, waiting},
		},
	}
	c := f.client(t)
	want := &Expected{Assets: []ExpectedAsset{{MRN: assetA}}, UnresolvedLineage: []ExpectedLineage{{Source: assetA, Target: uncatalog, Type: "FEEDS"}}}
	r := record(func(tb testing.TB) {
		AssertRunAssets(tb, c, &JobRun{ID: "r1"}, want)
		AssertIdempotentRun(tb, c, &JobRun{ID: "r1"}, &JobRun{ID: "r2"}, want)
	})
	if len(r.errs) != 0 {
		t.Errorf("a declared unresolved edge failed the checks:\n%s", strings.Join(r.errs, "\n"))
	}
	if !strings.Contains(strings.Join(r.logs, "\n"), uncatalog) {
		t.Errorf("the waiting edge was not reported in the test log: %q", r.logs)
	}
}

func TestRunAssertionsFailOnAnUndeclaredWaitingEdge(t *testing.T) {
	waiting := RunEntity{EntityType: "lineage", EntityMRN: lineageEntityKey("FEEDS", assetA, uncatalog), Status: "waiting"}
	f := &fakeAPI{
		assets: map[string]bool{assetA: true},
		entities: map[string][]RunEntity{
			"r1": {{EntityType: "asset", EntityMRN: assetA, Status: "created"}, waiting},
			"r2": {{EntityType: "asset", EntityMRN: assetA, Status: "unchanged"}, waiting},
		},
	}
	c := f.client(t)
	want := &Expected{Assets: []ExpectedAsset{{MRN: assetA}}}
	r := record(func(tb testing.TB) { AssertRunAssets(tb, c, &JobRun{ID: "r1"}, want) })
	if !strings.Contains(strings.Join(r.errs, "\n"), "extra   "+waiting.EntityMRN) {
		t.Errorf("AssertRunAssets let an undeclared waiting edge through, got %q", r.errs)
	}
	r = record(func(tb testing.TB) { AssertIdempotentRun(tb, c, &JobRun{ID: "r1"}, &JobRun{ID: "r2"}, want) })
	if !strings.Contains(strings.Join(r.errs, "\n"), "waiting lineage "+waiting.EntityMRN) {
		t.Errorf("AssertIdempotentRun let an undeclared waiting edge through, got %q", r.errs)
	}
}

func TestRunAssertionsFailOnADeclaredEdgeThatFailed(t *testing.T) {
	failed := RunEntity{EntityType: "lineage", EntityMRN: lineageEntityKey("FEEDS", assetA, uncatalog), Status: "failed"}
	f := &fakeAPI{
		assets:   map[string]bool{assetA: true},
		entities: map[string][]RunEntity{"r1": {{EntityType: "asset", EntityMRN: assetA, Status: "created"}, failed}},
	}
	c := f.client(t)
	want := &Expected{Assets: []ExpectedAsset{{MRN: assetA}}, UnresolvedLineage: []ExpectedLineage{{Source: assetA, Target: uncatalog, Type: "FEEDS"}}}
	r := record(func(tb testing.TB) { AssertRunAssets(tb, c, &JobRun{ID: "r1"}, want) })
	if !strings.Contains(strings.Join(r.errs, "\n"), "failed lineage "+failed.EntityMRN) {
		t.Errorf("an edge that failed passed as one that waits, got %q", r.errs)
	}
}

func TestRunAssertionsFailWhenADeclaredUnresolvedEdgeIsMissing(t *testing.T) {
	f := &fakeAPI{
		assets:   map[string]bool{assetA: true},
		entities: map[string][]RunEntity{"r1": {{EntityType: "asset", EntityMRN: assetA, Status: "created"}}},
	}
	c := f.client(t)
	want := &Expected{Assets: []ExpectedAsset{{MRN: assetA}}, UnresolvedLineage: []ExpectedLineage{{Source: assetA, Target: uncatalog, Type: "FEEDS"}}}
	r := record(func(tb testing.TB) { AssertRunAssets(tb, c, &JobRun{ID: "r1"}, want) })
	if !strings.Contains(strings.Join(r.errs, "\n"), "missing "+lineageEntityKey("FEEDS", assetA, uncatalog)) {
		t.Errorf("a declared unresolved edge the run never recorded passed, got %q", r.errs)
	}
}

func TestAssertIdempotentRunCountsAFailedEdgeBetweenCataloguedAssets(t *testing.T) {
	failed := RunEntity{EntityType: "lineage", EntityMRN: lineageEntityKey("FEEDS", assetA, assetB), Status: "failed"}
	f := &fakeAPI{
		assets: map[string]bool{assetA: true, assetB: true},
		entities: map[string][]RunEntity{
			"r1": {{EntityType: "asset", EntityMRN: assetA, Status: "created"}, failed},
			"r2": {{EntityType: "asset", EntityMRN: assetA, Status: "unchanged"}, failed},
		},
	}
	c := f.client(t)
	want := &Expected{Assets: []ExpectedAsset{{MRN: assetA}}}
	r := record(func(tb testing.TB) { AssertIdempotentRun(tb, c, &JobRun{ID: "r1"}, &JobRun{ID: "r2"}, want) })
	if !strings.Contains(strings.Join(r.errs, "\n"), "failed lineage "+lineageEntityKey("FEEDS", assetA, assetB)) {
		t.Errorf("a failed edge between two catalogued assets must still fail the check, got %q", r.errs)
	}
}

func TestTimestampKindAcceptsOffsetsWithoutAColon(t *testing.T) {
	for _, s := range []string{"2026-12-08T10:00:00.000+0000", "2026-12-08T10:00:00+0000", "2026-12-08T10:00:00.123456+0100", "2026-12-08T10:00:00Z", "2026-12-08 10:00:00"} {
		if !kindOK("timestamp", s) {
			t.Errorf("%q is not taken for a timestamp", s)
		}
	}
	for _, s := range []string{"", "yesterday", "2026-12-08T10:00:00+00"} {
		if kindOK("timestamp", s) {
			t.Errorf("%q is taken for a timestamp", s)
		}
	}
}

// TestSourceDownCancelsALateRunBeforeTheNextStep runs SourceDown in a child process against a fake Marmot whose source-down run would go on for 30 s after the step's 1 s timeout, and requires that the step cancels it and the pipeline is not triggered again until it has stopped.
func TestSourceDownCancelsALateRunBeforeTheNextStep(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSourceDownHelperProcess$", "-test.v")
	cmd.Env = append(os.Environ(), "E2E_HARNESS_HELPER=sourcedown")
	out, _ := cmd.CombinedOutput()
	text := string(out)
	if !strings.Contains(text, "job run r1 still running after 1s") {
		t.Fatalf("the source-down step did not fail on its timeout:\n%s", text)
	}
	if !strings.Contains(text, "CANCEL r1") {
		t.Errorf("the run the timeout left going was not cancelled:\n%s", text)
	}
	if !strings.Contains(text, "TRIGGER r2") {
		t.Errorf("the pipeline was not run again after the step failed:\n%s", text)
	}
	if strings.Contains(text, "OVERLAP") {
		t.Errorf("the pipeline ran again while the source-down run was still going:\n%s", text)
	}
}

func TestSourceDownHelperProcess(t *testing.T) {
	if os.Getenv("E2E_HARNESS_HELPER") != "sourcedown" {
		return
	}
	SourceDownTimeout = time.Second
	var mu sync.Mutex
	var firstEnds time.Time
	cancelled := false
	triggers := 0
	r1 := func() string {
		switch {
		case cancelled:
			return "cancelled"
		case time.Now().Before(firstEnds):
			return "running"
		}
		return "succeeded"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ingestion/schedules/p1/trigger":
			triggers++
			id := fmt.Sprintf("r%d", triggers)
			if triggers == 1 {
				firstEnds = time.Now().Add(30 * time.Second)
			} else if r1() == "running" {
				fmt.Println("OVERLAP")
			}
			fmt.Println("TRIGGER", id)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "status": "running"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ingestion/runs/r1/cancel":
			fmt.Println("CANCEL r1")
			cancelled = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/ingestion/runs/r1":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "r1", "status": r1()})
		case r.URL.Path == "/api/v1/ingestion/runs/r2":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "r2", "status": "succeeded"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{T: &Target{URL: srv.URL, APIKey: "test"}, http: srv.Client()}
	SourceDown(t, c, &Pipeline{ID: "p1", Name: "p1"}, &Expected{}, func(testing.TB) func() { return func() {} })
}
