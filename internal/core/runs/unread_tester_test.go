package runs

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Written by a tester who did not write the change.

// Handing over the terms of the runs from before owners must not touch those of another owner of today.
func TestHandOver_TermsOfAnotherOwnerOfTodayStay(t *testing.T) {
	t.Parallel()
	for name, owners := range map[string][2]string{"two schedules": {"schedule:1", "schedule:2"}, "a person and their zone": {"user:1", "user:1/work"}} {
		t.Run(name, func(t *testing.T) {
			e := newLossEnv(t)
			e.go_(t, lossRun{owner: "none", terms: terms("Revenue", "Churn", "Old")}, shopFull())
			e.go_(t, lossRun{owner: owners[0], terms: terms("Revenue", "Churn")}, shopFull())
			for range 2 {
				e.go_(t, lossRun{owner: owners[1], terms: terms("Revenue", "Churn")}, shopFull())
			}
			e.go_(t, lossRun{owner: owners[1], terms: terms("Revenue")}, shopFull())
			assert.True(t, e.termLive(t, "Churn"), "%s still sends it", owners[0])
			e.go_(t, lossRun{owner: owners[0], terms: terms("Revenue")}, shopFull())
			assert.False(t, e.termLive(t, "Churn"), "nobody sends it any more")
			assert.True(t, e.termLive(t, "Revenue"))
		})
	}
}

// A person gives a pipeline a zone in the very run in which the source is down. Nothing of theirs may go, and the zone starts well afterwards.
func TestHandOver_AZoneThatStartsWithFailedReads(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue")}, shopFull())
	for range 3 {
		e.go_(t, lossRun{owner: "user:1/work"}, sent{})
		r := e.go_(t, lossRun{owner: "user:1/work", full: true}, sent{})
		assert.Empty(t, r.Warnings, "nothing of the zone's is there to keep")
	}
	assert.Len(t, e.here(t, "db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"), 6)
	require.True(t, e.termLive(t, "Revenue"))

	w := func(s sent) sent { return zoned(s, "work") }
	e.go_(t, lossRun{owner: "user:1/work", terms: terms("Order")}, w(shopFull()))
	r := e.go_(t, lossRun{owner: "user:1/work", terms: terms("Order")}, sent{})
	assert.NotEmpty(t, r.Warnings, "now it has a baseline of its own, so an empty run is said")
	assert.True(t, e.has(t, inZone(at("table/a"), "work")))
	assert.True(t, e.termLive(t, "Order"))
	assert.Len(t, e.here(t, "db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"), 6)
}

// destroy is what marmot ingest --destroy --zone sends for one source.
func (e *lossEnv) destroy(t *testing.T, owner string) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, "lab", "proxmox", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(RemoveAll(ctx), run.RunID, nil, nil, nil, nil, nil, "lab", "proxmox")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return r
}

var shopNames = []string{"db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"}

// Whatever the plugin says, an empty run removes nothing, says so once a run, and the next good run goes on as if it had not been there.
func TestNothingFound_AndThenTheSourceComesBack(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		for _, status := range []plugin.RunStatus{plugin.StatusCompleted, plugin.StatusFailed} {
			t.Run(fmt.Sprintf("full_%v_%s", full, status), func(t *testing.T) {
				e, clean := newLossEnv(t), newLossEnv(t)
				first, second := lossRun{full: full, terms: terms("Revenue", "Churn")}, lossRun{full: full, terms: terms("Revenue")}
				e.go_(t, first, shopFull())
				before := e.inventory(t)
				for range 3 {
					r := e.go_(t, lossRun{full: full, status: status}, sent{})
					assert.Len(t, r.Warnings, 1, "%q", r.Warnings)
					assert.Empty(t, r.StaleEntitiesRemoved)
					assert.Equal(t, before, e.inventory(t))
				}
				clean.go_(t, first, shopFull())
				for _, x := range []*lossEnv{e, clean} {
					r := x.go_(t, second, things([]string{"db/shop", "schema/s", "table/a", "db/crm", "table/c"}, [2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}, [2]string{"db/crm", "table/c"}))
					assert.Empty(t, r.Warnings)
				}
				assert.Equal(t, clean.inventory(t), e.inventory(t), "the empty runs left a trace")
				assert.False(t, e.has(t, at("table/b")))
				assert.False(t, e.termLive(t, "Churn"))
			})
		}
	}
}

// Taken at its word counts for a container found empty while something else was found.
func TestNothingFound_AContainerFoundEmptyIsBelieved(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{full: true}, shopFull())
	r := e.go_(t, lossRun{full: true}, things([]string{"db/shop", "schema/s", "table/a", "db/crm"}, [2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}))
	assert.Empty(t, r.Warnings)
	assert.ElementsMatch(t, []string{"db/shop", "schema/s", "table/a", "db/crm"}, e.here(t, shopNames...))
}

// A run whose only assets can't be used found nothing.
func TestNothingFound_AnUnusableAssetIsNoSign(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{full: true, terms: terms("Revenue")}, shopFull())
	bad := things([]string{"db/shop"})
	bad.assets[0].MRN = nil
	bad.assets[0].Name = ""
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, "lab", "proxmox", "tester", "schedule:1", plugin.RawPluginConfig{})
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(ReadInFull(ctx), run.RunID, bad.assets, nil, nil, nil, nil, "lab", "proxmox")
	if err == nil {
		t.Logf("warnings %q", r.Warnings)
	}
	assert.Len(t, e.here(t, shopNames...), 6)
	assert.True(t, e.termLive(t, "Revenue"))
}

// A pipeline that has only ever had glossary terms, or only links between assets of others.
func TestNothingFound_PipelinesWithoutAssets(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("terms_full_%v", full), func(t *testing.T) {
			e := newLossEnv(t)
			e.go_(t, lossRun{full: full, terms: terms("Revenue", "Churn")}, sent{})
			r := e.go_(t, lossRun{full: full}, sent{})
			assert.Len(t, r.Warnings, 1, "%q", r.Warnings)
			assert.True(t, e.termLive(t, "Revenue") && e.termLive(t, "Churn"))
			r = e.go_(t, lossRun{full: full, terms: terms("Revenue")}, sent{})
			assert.Empty(t, r.Warnings)
			assert.True(t, e.termLive(t, "Revenue"))
			assert.False(t, e.termLive(t, "Churn"), "a term that is dropped goes")
			e.destroy(t, "schedule:1")
			assert.False(t, e.termLive(t, "Revenue"))
		})
		t.Run(fmt.Sprintf("links_full_%v", full), func(t *testing.T) {
			e := newLossEnv(t)
			e.go_(t, lossRun{pipeline: "other", owner: "schedule:9"}, things([]string{"table/x", "table/y", "table/z"}))
			ab, bc := edge("FEEDS", at("table/x"), at("table/y")), edge("FEEDS", at("table/y"), at("table/z"))
			e.go_(t, lossRun{full: full}, sent{edges: []LineageInput{ab, bc}})
			r := e.go_(t, lossRun{full: full}, sent{})
			assert.Len(t, r.Warnings, 1, "%q", r.Warnings)
			assert.True(t, e.edgeExists(t, ab.Source, ab.Target) && e.edgeExists(t, bc.Source, bc.Target))
			e.go_(t, lossRun{full: full}, sent{edges: []LineageInput{ab}})
			assert.True(t, e.edgeExists(t, ab.Source, ab.Target))
			assert.False(t, e.edgeExists(t, bc.Source, bc.Target), "a link that is dropped goes")
			e.destroy(t, "schedule:1")
			assert.False(t, e.edgeExists(t, ab.Source, ab.Target))
			assert.Len(t, e.here(t, "table/x", "table/y", "table/z"), 3)
		})
	}
}

// Assets gone from a run that still sends terms: the assets stay, and so do the terms it doesn't send, as nothing tells what was read.
func TestNothingFound_ButTerms(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{full: true, terms: terms("Revenue", "Churn")}, shopFull())
	r := e.go_(t, lossRun{full: true, terms: terms("Revenue")}, sent{})
	assert.Len(t, r.Warnings, 1, "%q", r.Warnings)
	assert.Len(t, e.here(t, shopNames...), 6)
	e.go_(t, lossRun{full: true, terms: terms("Revenue")}, shopFull())
	assert.False(t, e.termLive(t, "Churn"))
}

// --destroy also takes away what empty runs and unread parts kept, and leaves what others send.
func TestDestroy_AfterRunsThatKept(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other", owner: "schedule:9", terms: terms("Revenue")}, things([]string{"table/a"}))
	e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue", "Churn")}, shopFull())
	e.go_(t, lossRun{owner: "user:1", notRead: []NotReadInput{{Type: "Table", Reason: "no"}}}, things([]string{"db/shop", "db/crm"}))
	e.go_(t, lossRun{owner: "user:1"}, sent{})
	require.Len(t, e.here(t, shopNames...), 6)
	r := e.destroy(t, "user:1")
	assert.Empty(t, r.Warnings)
	assert.Equal(t, []string{"table/a"}, e.here(t, shopNames...))
	assert.True(t, e.termLive(t, "Revenue"))
	assert.False(t, e.termLive(t, "Churn"))
	assert.Empty(t, e.destroy(t, "user:1").StaleEntitiesRemoved, "once more finds nothing")

	e.go_(t, lossRun{owner: "user:1", terms: terms("Churn")}, shopFull())
	assert.Len(t, e.here(t, shopNames...), 6, "the source can be read into Marmot again")
	assert.True(t, e.termLive(t, "Churn"))
}

// A zone whose runs found nothing yet is destroyed: what the runs without a zone sent is not its own.
func TestDestroy_AZoneThatNeverFoundAnything(t *testing.T) {
	t.Parallel()
	for _, tried := range []bool{false, true} {
		e := newLossEnv(t)
		e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue")}, shopFull())
		if tried {
			e.go_(t, lossRun{owner: "user:1/work", full: true}, sent{})
		}
		e.destroy(t, "user:1/work")
		assert.Len(t, e.here(t, shopNames...), 6, "tried %v", tried)
		assert.True(t, e.termLive(t, "Revenue"))
		e.destroy(t, "user:1")
		assert.Empty(t, e.here(t, shopNames...))
		assert.False(t, e.termLive(t, "Revenue"))
	}
}

// Seed 204 of TestModel_BadRunsLeaveNoTrace: what bad runs during a move to a zone left behind goes with the command the warning gives.
func TestDestroy_ClearsWhatAnEarlierZoneKeeps(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	history := plan(rand.New(rand.NewSource(204+77)), "user:1", "user:1/work", "work", 14) //nolint:gosec // G404: a history that can be told again
	e.tell(t, history, true)
	left := "mrn://asset/table/proxmox@work/12"
	require.True(t, e.has(t, left))
	e.destroy(t, "user:1")
	assert.False(t, e.has(t, left))
	for _, a := range history[len(history)-1].s.assets {
		assert.True(t, e.has(t, *a.MRN), "%s is still sent", *a.MRN)
	}
}

// marmot ingest --destroy without --zone takes the whole pipeline, whoever ran it, also after runs that kept everything.
func TestDestroy_TheWholePipelineAfterAnEmptyRun(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other", owner: "schedule:9"}, things([]string{"table/a"}))
	e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue")}, shopFull())
	e.go_(t, lossRun{owner: "user:1/work", terms: terms("Order")}, zoned(shopFull(), "work"))
	for _, owner := range []string{"user:1", "user:1/work"} {
		e.go_(t, lossRun{owner: owner, full: true}, sent{})
		e.go_(t, lossRun{owner: owner, notRead: []NotReadInput{{Type: "Table", Reason: "no"}}}, zoned(things([]string{"db/shop"}), "work"))
		e.go_(t, lossRun{owner: owner}, sent{})
	}
	_, err := e.service.DestroyPipeline(context.Background(), "lab")
	require.NoError(t, err)
	assert.Equal(t, []string{"table/a"}, e.here(t, shopNames...))
	// table/a is one asset with the other pipeline's, which had moved into the zone.
	assert.False(t, e.has(t, inZone(at("db/shop"), "work")) || e.has(t, inZone(at("schema/s"), "work")))
	assert.False(t, e.termLive(t, "Revenue") || e.termLive(t, "Order"))
}

// Somebody's own run may say remove_all under the names of a pipeline others run. It takes nothing of theirs: not of a person, a zone, a schedule or the runs from before owners.
func TestRemoveAll_WithTheNamesOfAnotherPipeline(t *testing.T) {
	t.Parallel()
	for _, theirs := range []string{"user:ana", "user:ana/home", "schedule:1", "none"} {
		for _, bobRanItToo := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_too_%v", strings.ReplaceAll(theirs, "/", "_"), bobRanItToo), func(t *testing.T) {
				e := newLossEnv(t)
				if bobRanItToo {
					e.go_(t, lossRun{owner: "user:bob", terms: terms("Revenue", "Churn")}, shopFull())
				}
				e.go_(t, lossRun{owner: theirs, terms: terms("Revenue", "Churn")}, shopFull())
				before := e.inventory(t)

				ctx := context.Background()
				for _, names := range [][2]string{{"mine", "proxmox"}, {"lab", "files"}, {"mine", "files"}, {"lab", "proxmox"}} {
					run, err := e.service.StartRunAs(ctx, names[0], names[1], "bob", "user:bob", plugin.RawPluginConfig{})
					require.NoError(t, err)
					_, err = e.service.ProcessEntities(RemoveAll(ctx), run.RunID, nil, nil, nil, nil, nil, "lab", "proxmox")
					if err != nil {
						t.Logf("%v: %v", names, err)
					}
					require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
					after := e.inventory(t)
					assert.Empty(t, minus(before, after), "%v took what %s sent", names, theirs)
				}
				r := e.go_(t, lossRun{owner: theirs, terms: terms("Revenue", "Churn")}, shopFull())
				assert.Empty(t, r.StaleEntitiesRemoved)
				assert.Equal(t, before, e.inventory(t))
			})
		}
	}
}
