package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/plugin-sdk/mrn"
)

type trial struct {
	*docsTestEnv
	assets asset.Service
}

func newTrial(t *testing.T) *trial {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	edges := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(pool))
	return &trial{assets: assets, docsTestEnv: &docsTestEnv{pool: pool, lineage: edges, docs: docs,
		service: NewService(NewPostgresRepository(pool), assets, edges, nil, docs, recorder)}}
}

type sent struct {
	assets []CreateAssetInput
	edges  []LineageInput
	docs   []DocumentationInput
}

func (e *trial) as(t *testing.T, pipeline, owner string, s sent, status plugin.RunStatus, parts ...NotReadInput) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, pipeline, "proxmox", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(sending(ctx, s.assets), run.RunID, s.assets, s.edges, s.docs, nil, nil, pipeline, "proxmox", parts...)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, status, &plugin.RunSummary{}, ""))
	return r
}

func (e *trial) ok(t *testing.T, s sent, parts ...NotReadInput) *ProcessAssetsResponse {
	t.Helper()
	return e.as(t, "lab", "schedule:1", s, plugin.StatusCompleted, parts...)
}

func (e *trial) has(t *testing.T, m string) bool {
	t.Helper()
	found, err := e.assets.GetByMRNs(context.Background(), []string{m})
	require.NoError(t, err)
	return found[m] != nil
}

// things turns "kind/name" into assets and "a>b" into CONTAINS edges.
func things(assets []string, contains ...[2]string) sent {
	var s sent
	for _, a := range assets {
		for i := range a {
			if a[i] == '/' {
				s.assets = append(s.assets, lab(a[:i], a[i+1:]))
				break
			}
		}
	}
	for _, c := range contains {
		s.edges = append(s.edges, edge("CONTAINS", at(c[0]), at(c[1])))
	}
	return s
}

func at(a string) string {
	return "mrn://asset/" + a[:indexSlash(a)] + "/proxmox/" + a[indexSlash(a)+1:]
}

func indexSlash(a string) int {
	for i := range a {
		if a[i] == '/' {
			return i
		}
	}
	return -1
}

func TestUnread_DisksOfAClusterStayWhenTheirGuestMigratesInsideTheCluster(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1", "disk/1"},
		[2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b"}, [2]string{"node/a", "vm/1"}, [2]string{"vm/1", "disk/1"}))
	noDisks := NotReadInput{Under: at("cluster/c"), Type: "disk", Reason: "The token can't read disks."}
	// The guest migrates from a to b; the disks can't be read.
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1"},
		[2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b"}, [2]string{"node/b", "vm/1"}), noDisks)
	assert.True(t, e.has(t, at("disk/1")), "no run could read the disk")
	assert.True(t, e.edgeExists(t, at("vm/1"), at("disk/1")))
}

func TestUnread_DisksOfANodeStayWhenTheirGuestMigratesToIt(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/a", "node/b", "vm/1", "disk/1"}, [2]string{"node/a", "vm/1"}, [2]string{"vm/1", "disk/1"}))
	e.ok(t, things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}),
		NotReadInput{Under: at("node/a"), Type: "disk", Reason: "No disks of a."}, NotReadInput{Under: at("node/b"), Type: "disk", Reason: "No disks of b."})
	assert.True(t, e.has(t, at("disk/1")), "the disks of both nodes were unread")
}

func TestUnread_AnUnreadTypeStaysWhenTheFolderAboveItGoes(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pool/p", "vm/1"}, [2]string{"cluster/c", "pool/p"}, [2]string{"pool/p", "vm/1"}))
	part := NotReadInput{Under: at("cluster/c"), Type: "vm", Reason: "The token can't read guests."}
	for run := range 3 {
		e.ok(t, things([]string{"cluster/c"}), part)
		assert.True(t, e.has(t, at("vm/1")), "unread run %d", run+1)
	}
}

func TestUnread_AnUnreadTypeStaysAfterAPersonDeletesTheFolderAboveIt(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pool/p", "vm/1"}, [2]string{"cluster/c", "pool/p"}, [2]string{"pool/p", "vm/1"}))
	require.NoError(t, e.assets.Delete(context.Background(), mustID(t, e.assets, at("pool/p"))))
	for run := range 3 {
		e.ok(t, things([]string{"cluster/c"}), NotReadInput{Under: at("cluster/c"), Type: "vm", Reason: "x."}, NotReadInput{Under: at("cluster/c"), Type: "pool", Reason: "y."})
		assert.True(t, e.has(t, at("vm/1")), "unread run %d", run+1)
	}
}

func TestUnread_AnUnreadNodeKeepsItsLinkToAStorageANewNodeAlsoShares(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/a", "node/b", "storage/nas"}, [2]string{"node/a", "storage/nas"}, [2]string{"node/b", "storage/nas"}))
	e.ok(t, things([]string{"node/a", "node/c", "storage/nas"}, [2]string{"node/a", "storage/nas"}, [2]string{"node/c", "storage/nas"}),
		NotReadInput{Under: at("node/b"), Reason: "The node b is off."})
	assert.True(t, e.edgeExists(t, at("node/b"), at("storage/nas")), "b could not be read, and a shared storage has not moved")
}

func inZone(m, zone string) string { return mrn.MustCanonical(mrnOf(m).WithZone(zone).String()) }

func mrnOf(m string) mrn.MRN {
	parsed, err := mrn.ParseMRN(m)
	if err != nil {
		panic(err)
	}
	return parsed
}

// zoned puts every asset of s in a zone.
func zoned(s sent, zone string) sent {
	for i := range s.assets {
		m := inZone(*s.assets[i].MRN, zone)
		s.assets[i].MRN = &m
	}
	for i := range s.edges {
		s.edges[i].Source, s.edges[i].Target = inZone(s.edges[i].Source, zone), inZone(s.edges[i].Target, zone)
	}
	return s
}

func TestUnread_OnePersonsSecondSystemNeverRemovesTheFirst(t *testing.T) {
	t.Parallel()
	full := func() sent { return things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}) }
	partly := func() sent { return things([]string{"node/a"}) }
	for name, part := range map[string]*NotReadInput{
		"everything read": nil,
		"under":           {Under: inZone(at("node/b"), "work"), Reason: "The node b is off."},
		"type":            {Type: "vm", Reason: "The token can't read guests."},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			// One person runs one pipeline file against two systems, each with its zone, as startRun names the owner.
			e.as(t, "lab", "user:1/home", zoned(full(), "home"), plugin.StatusCompleted)
			var parts []NotReadInput
			if part != nil {
				parts = append(parts, *part)
			}
			r := e.as(t, "lab", "user:1/work", zoned(partly(), "work"), plugin.StatusCompleted, parts...)
			t.Log(r.Warnings)
			e.as(t, "lab", "user:1/work", zoned(full(), "work"), plugin.StatusCompleted)
			for _, m := range []string{"node/a", "node/b", "vm/1"} {
				assert.True(t, e.has(t, inZone(at(m), "home")), "%s of the home system is still there", m)
			}
		})
	}
}

func TestUnread_APersonSetsAZoneWhileANodeIsOff(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := func() sent { return things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}) }
	e.as(t, "lab", "user:1", full(), plugin.StatusCompleted)
	id := mustID(t, e.assets, at("vm/1"))
	off := NotReadInput{Under: inZone(at("node/b"), "home"), Reason: "The node b is off."}
	for range 3 {
		e.as(t, "lab", "user:1/home", zoned(things([]string{"node/a"}), "home"), plugin.StatusCompleted, off)
		assert.True(t, e.has(t, at("vm/1")))
		assert.True(t, e.edgeExists(t, at("node/b"), at("vm/1")))
	}
	e.as(t, "lab", "user:1/home", zoned(full(), "home"), plugin.StatusCompleted)
	assert.Equal(t, id, mustID(t, e.assets, inZone(at("vm/1"), "home")), "the same asset, moved to the zone")
	e.as(t, "lab", "user:1/home", zoned(things([]string{"node/a"}), "home"), plugin.StatusCompleted)
	assert.False(t, e.has(t, inZone(at("vm/1"), "home")))
	assert.False(t, e.has(t, at("vm/1")))
}

// The first system may still run without a zone after the second one was given its own.
func TestUnread_ASecondSystemWithAZoneNeverRemovesTheFirstWithoutOne(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	first := func() sent { return things([]string{"node/x", "vm/9"}, [2]string{"node/x", "vm/9"}) }
	e.as(t, "lab", "user:1", first(), plugin.StatusCompleted)
	partly := func() sent { return zoned(things([]string{"node/a"}), "work") }
	e.as(t, "lab", "user:1/work", partly(), plugin.StatusCompleted, NotReadInput{Type: "vm", Reason: "The token can't read guests."})
	for range 2 {
		r := e.as(t, "lab", "user:1/work", partly(), plugin.StatusCompleted)
		assert.Empty(t, r.StaleEntitiesRemoved)
		assert.True(t, e.has(t, at("vm/9")))
		assert.True(t, e.edgeExists(t, at("node/x"), at("vm/9")))
	}
	e.as(t, "lab", "user:1", things([]string{"node/x"}), plugin.StatusCompleted)
	assert.False(t, e.has(t, at("vm/9")), "its own system no longer has it")
}

func TestUnread_TwoOwnersInheritOneBaselineWithAPartUnread(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := func() sent { return things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}) }
	off := NotReadInput{Under: at("node/b"), Reason: "The node b is off."}
	e.as(t, "lab", "", full(), plugin.StatusCompleted)
	for _, owner := range []string{"user:1", "user:2"} {
		e.as(t, "lab", owner, things([]string{"node/a"}), plugin.StatusCompleted, off)
	}
	e.as(t, "lab", "user:1", things([]string{"node/a"}), plugin.StatusCompleted)
	assert.True(t, e.has(t, at("vm/1")), "user 2 still can't read b")
	e.as(t, "lab", "user:2", things([]string{"node/a"}), plugin.StatusCompleted)
	assert.False(t, e.has(t, at("vm/1")))
}

func TestUnread_FailedAndCancelledRunsBetweenUnreadOnes(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"})
	full.docs = []DocumentationInput{{AssetMRN: at("vm/1"), Content: "notes", Type: "notes"}}
	off := NotReadInput{Under: at("node/b"), Reason: "The node b is off."}
	e.ok(t, full)
	for _, status := range []plugin.RunStatus{plugin.StatusFailed, plugin.StatusCancelled, plugin.StatusCompleted, plugin.StatusFailed, plugin.StatusCompleted} {
		e.as(t, "lab", "schedule:1", things([]string{"node/a"}), status, off)
		assert.True(t, e.has(t, at("vm/1")))
		assert.Len(t, e.stored(t, at("vm/1")), 1)
	}
	e.ok(t, things([]string{"node/a", "node/b"}))
	assert.False(t, e.has(t, at("vm/1")))
	assert.Empty(t, e.stored(t, at("vm/1")))
}

func TestUnread_CyclesAndSelfReferences(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/x", "node/a", "node/b", "vm/1"}, [2]string{"node/a", "node/b"}, [2]string{"node/b", "node/a"}, [2]string{"node/b", "vm/1"}))
	for range 2 {
		e.ok(t, things([]string{"node/x"}), NotReadInput{Under: at("vm/1"), Reason: "v."}, NotReadInput{Under: at("node/a"), Reason: "a."})
		assert.True(t, e.has(t, at("vm/1")))
	}
	e.ok(t, things([]string{"node/x"}))
	for _, m := range []string{"node/a", "node/b", "vm/1"} {
		assert.False(t, e.has(t, at(m)))
	}
}

func TestUnread_DestroyingAPipelineRemovesWhatItKept(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}))
	e.ok(t, things([]string{"node/a"}), NotReadInput{Under: at("node/b"), Reason: "off."})
	_, err := e.service.DestroyPipeline(context.Background(), "lab")
	require.NoError(t, err)
	for _, m := range []string{"node/a", "node/b", "vm/1"} {
		assert.False(t, e.has(t, at(m)))
	}
}

func TestUnread_AWaitingLinkOfAnUnreadPart(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"})
	full.edges = append(full.edges, edge("DEPENDS_ON", at("db/x"), at("vm/1")))
	off := NotReadInput{Under: at("node/b"), Reason: "off."}
	e.ok(t, full)
	e.ok(t, things([]string{"node/a"}), off)
	e.as(t, "other", "schedule:2", things([]string{"db/x"}), plugin.StatusCompleted)
	e.ok(t, things([]string{"node/a"}), off)
	t.Log("link made while the part is unread:", e.edgeExists(t, at("db/x"), at("vm/1")))
	e.ok(t, full)
	assert.True(t, e.edgeExists(t, at("db/x"), at("vm/1")))
}

func TestUnread_AnUnreadGuestAPersonRenamed(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := things([]string{"node/a", "node/b", "vm/1", "disk/1"}, [2]string{"node/b", "vm/1"}, [2]string{"vm/1", "disk/1"})
	full.docs = []DocumentationInput{{AssetMRN: at("vm/1"), Content: "notes", Type: "notes"}}
	e.ok(t, full)
	id := mustID(t, e.assets, at("vm/1"))
	require.NoError(t, e.assets.MoveMRN(context.Background(), id, at("vm/one"), "renamed"))
	for range 3 {
		e.ok(t, things([]string{"node/a"}), NotReadInput{Under: at("node/b"), Reason: "off."})
		assert.True(t, e.has(t, at("vm/one")))
		assert.True(t, e.has(t, at("disk/1")))
		assert.True(t, e.edgeExists(t, at("node/b"), at("vm/one")))
		assert.True(t, e.edgeExists(t, at("vm/one"), at("disk/1")))
		assert.Len(t, e.stored(t, at("vm/one")), 1)
	}
	e.ok(t, full)
	assert.Equal(t, id, mustID(t, e.assets, at("vm/one")))
	e.ok(t, things([]string{"node/a", "node/b"}))
	assert.False(t, e.has(t, at("vm/one")))
	assert.False(t, e.has(t, at("disk/1")))
}

func TestUnread_AnUnreadTypeStaysWhenAnotherPluginNamesTheTypeOtherwise(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"lab", "other"} {
		t.Run(first+" first", func(t *testing.T) {
			e := newTrial(t)
			mine := things([]string{"node/a", "vm/1"})
			theirs := things([]string{"vm/1", "node/z"})
			theirs.assets[0].Type = "Virtual Machine"
			if first == "lab" {
				e.ok(t, mine)
			}
			e.as(t, "other", "schedule:2", theirs, plugin.StatusCompleted)
			e.ok(t, mine)
			unread := NotReadInput{Type: "vm", Reason: "The token can't read guests."}
			e.ok(t, things([]string{"node/a"}), unread)
			e.as(t, "other", "schedule:2", things([]string{"node/z"}), plugin.StatusCompleted)
			assert.True(t, e.has(t, at("vm/1")), "the lab pipeline still can't read its guests")
		})
	}
}

func TestUnread_UnderIsWrittenInOtherLetterCase(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "node/b", "vm/1"}, [2]string{"cluster/c", "node/b"}, [2]string{"node/b", "vm/1"}))
	e.ok(t, things([]string{"cluster/c"}), NotReadInput{Under: "mrn://asset/Node/Proxmox/b", Reason: "off."}, NotReadInput{Type: "VM", Reason: "x."})
	assert.True(t, e.has(t, at("node/b")))
	assert.True(t, e.has(t, at("vm/1")))
}

func TestUnread_AWithdrawnAssetAnotherPipelineKeepsDoesNotComeBackThroughTheUnreadPart(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := func() sent { return things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}) }
	off := NotReadInput{Under: at("node/b"), Reason: "off."}
	e.ok(t, full())
	e.as(t, "other", "schedule:2", full(), plugin.StatusCompleted)
	for range 3 {
		e.ok(t, things([]string{"node/a"}), off)
		e.as(t, "other", "schedule:2", things([]string{"node/a"}), plugin.StatusCompleted, off)
	}
	_, err := e.service.DestroyPipeline(context.Background(), "other")
	require.NoError(t, err)
	assert.True(t, e.has(t, at("vm/1")), "the first pipeline still keeps it")
	t.Log("link after the other pipeline was destroyed:", e.edgeExists(t, at("node/b"), at("vm/1")))
	e.ok(t, things([]string{"node/a", "node/b"}))
	assert.False(t, e.has(t, at("vm/1")))
}

// Second round by the tester of "not read": places, holders and earlier owners.

var guestsUnread = NotReadInput{Under: at("cluster/c"), Type: "vm", Reason: "The token can't read guests."}

// placed leaves the lab pipeline with the remembered place cluster/c > vm/1, a link it never sent.
func placed(t *testing.T, e *trial) {
	t.Helper()
	e.ok(t, things([]string{"cluster/c", "pool/p", "vm/1"}, [2]string{"cluster/c", "pool/p"}, [2]string{"pool/p", "vm/1"}))
	e.ok(t, things([]string{"cluster/c"}), guestsUnread)
	require.True(t, e.has(t, at("vm/1")))
	require.False(t, e.edgeExists(t, at("cluster/c"), at("vm/1")), "a place is not lineage")
}

func TestUnread_APlaceDoesNotKeepALinkAnotherPipelineStopsSending(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	placed(t, e)
	other := func(s sent) { e.as(t, "other", "schedule:2", s, plugin.StatusCompleted) }
	other(things([]string{"cluster/c", "vm/1"}, [2]string{"cluster/c", "vm/1"}))
	other(things([]string{"cluster/c", "vm/1"}))
	assert.False(t, e.edgeExists(t, at("cluster/c"), at("vm/1")), "only the other pipeline ever sent it")
	e.ok(t, things([]string{"cluster/c", "vm/1"}))
	other(things([]string{"cluster/c", "vm/1"}))
	assert.False(t, e.edgeExists(t, at("cluster/c"), at("vm/1")), "and nobody sends it now")
}

func TestUnread_DestroyingAPipelineLeavesALinkItOnlyRemembered(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"another pipeline", "a person"} {
		t.Run(by, func(t *testing.T) {
			e := newTrial(t)
			placed(t, e)
			e.as(t, "other", "schedule:2", things([]string{"cluster/c", "vm/1"}), plugin.StatusCompleted)
			if by == "a person" {
				_, err := e.lineage.CreateDirectLineage(context.Background(), at("cluster/c"), at("vm/1"), "CONTAINS", "")
				require.NoError(t, err)
			} else {
				e.as(t, "other", "schedule:2", things([]string{"cluster/c", "vm/1"}, [2]string{"cluster/c", "vm/1"}), plugin.StatusCompleted)
			}
			require.True(t, e.edgeExists(t, at("cluster/c"), at("vm/1")))
			_, err := e.service.DestroyPipeline(context.Background(), "lab")
			require.NoError(t, err)
			assert.True(t, e.edgeExists(t, at("cluster/c"), at("vm/1")), "the destroyed pipeline never sent it")
		})
	}
}

func TestUnread_AGuestOfAnOffNodeSeenOnlyThroughANewPool(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	off := NotReadInput{Under: at("node/b"), Reason: "The node b is off."}
	e.ok(t, things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}))
	e.ok(t, things([]string{"node/a", "pool/p", "vm/1"}, [2]string{"pool/p", "vm/1"}), off)
	assert.True(t, e.edgeExists(t, at("node/b"), at("vm/1")), "a pool is no other node")
	e.ok(t, things([]string{"node/a"}), off)
	assert.True(t, e.has(t, at("vm/1")), "b is still off")
}

func TestUnread_APlaceUnderAnAssetThePipelineOnlyLinksTo(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.as(t, "other", "schedule:2", things([]string{"cluster/c"}), plugin.StatusCompleted)
	e.ok(t, things([]string{"node/x", "pool/p", "vm/1"}, [2]string{"cluster/c", "pool/p"}, [2]string{"pool/p", "vm/1"}))
	for run := range 3 {
		e.ok(t, things([]string{"node/x"}), guestsUnread)
		assert.True(t, e.has(t, at("vm/1")), "unread run %d", run+1)
	}
}

func TestUnread_PlacesOverManyRunsThenRead(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pool/p", "vm/1", "vm/2", "disk/1"}, [2]string{"cluster/c", "pool/p"}, [2]string{"pool/p", "vm/1"}, [2]string{"pool/p", "vm/2"}, [2]string{"vm/1", "disk/1"}))
	for i := range 6 {
		pool := []string{"pool/p", "pool/q"}[i%2]
		if i < 2 {
			e.ok(t, things([]string{"cluster/c"}), guestsUnread)
		} else {
			e.ok(t, things([]string{"cluster/c", pool}, [2]string{"cluster/c", pool}), guestsUnread)
		}
		for _, m := range []string{"vm/1", "vm/2", "disk/1"} {
			assert.True(t, e.has(t, at(m)), "%s in run %d", m, i)
		}
	}
	// vm/1 is read again in a new pool, vm/2 is gone.
	e.ok(t, things([]string{"cluster/c", "pool/q", "vm/1"}, [2]string{"cluster/c", "pool/q"}, [2]string{"pool/q", "vm/1"}))
	assert.True(t, e.has(t, at("vm/1")))
	assert.False(t, e.has(t, at("vm/2")))
	assert.False(t, e.has(t, at("disk/1")))
	assert.False(t, e.edgeExists(t, at("pool/p"), at("vm/1")))
	// A place left over would keep vm/1 while the cluster is unread, though it was read and is gone.
	baseline, _, err := NewPostgresRepository(e.pool).GetLastRunCheckpoints(context.Background(), "lab", "proxmox", "schedule:1", "")
	require.NoError(t, err)
	assert.NotContains(t, baseline, lineageCheckpointKey(containsEdge, at("cluster/c"), at("vm/1")))
	_, err = e.service.DestroyPipeline(context.Background(), "lab")
	require.NoError(t, err)
	assert.False(t, e.has(t, at("vm/1")))
}
