package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// zoneRun is a run of one person's pipeline file, with a zone or, when it is empty, without one.
func (e *trial) zoneRun(t *testing.T, zone string, s sent, parts ...NotReadInput) *ProcessAssetsResponse {
	t.Helper()
	if zone == "" {
		return e.as(t, "lab", "user:1", s, plugin.StatusCompleted, parts...)
	}
	return e.as(t, "lab", "user:1/"+zone, zoned(s, zone), plugin.StatusCompleted, parts...)
}

func TestZone_AnAssetTwoSystemsShareStaysWithTheOther(t *testing.T) {
	t.Parallel()
	// plain sends assets whose MRN has no zone, as plugins do for names that are unique everywhere.
	for name, first := range map[string]string{"the first without a zone": "user:1", "the first with a zone": "user:1/home"} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			plain := func(owner string, assets ...string) {
				e.as(t, "lab", owner, things(assets), plugin.StatusCompleted)
			}
			plain(first, "bucket/x")
			plain("user:1/work", "node/w", "bucket/x")
			plain("user:1/work", "node/w")
			assert.True(t, e.has(t, at("bucket/x")), "the first system still has it")
			plain(first, "node/a")
			assert.False(t, e.has(t, at("bucket/x")))
		})
	}
}

func TestZone_AnUnreadAssetTwoSystemsShareStaysWithTheOther(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	unread := NotReadInput{Type: "bucket", Reason: "The token can't list buckets."}
	run := func(owner string, assets []string, parts ...NotReadInput) {
		e.as(t, "lab", owner, things(assets), plugin.StatusCompleted, parts...)
	}
	run("user:1", []string{"node/a", "bucket/x"})
	run("user:1/work", []string{"node/w"}, unread)
	run("user:1/work", []string{"node/w", "bucket/x"})
	run("user:1", []string{"node/a"}, unread)
	run("user:1/work", []string{"node/w"})
	assert.True(t, e.has(t, at("bucket/x")), "the runs without a zone still can't read it")
	run("user:1", []string{"node/a"})
	assert.False(t, e.has(t, at("bucket/x")))
}

// A system is given its zone after a second system of the same person got one. What moved to the zone is the zone's alone.
func TestZone_AMovedAssetGoesWhenItsSystemDropsIt(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.zoneRun(t, "", things([]string{"vm/1", "vm/2"}))
	e.zoneRun(t, "home", things([]string{"vm/9"}))
	e.zoneRun(t, "work", things([]string{"vm/1", "vm/2"}))
	require.True(t, e.has(t, inZone(at("vm/2"), "work")))
	e.zoneRun(t, "work", things([]string{"vm/1"}))
	assert.False(t, e.has(t, inZone(at("vm/2"), "work")))
	assert.True(t, e.has(t, inZone(at("vm/9"), "home")))
}

// Whether a pipeline was given a zone or a second system came next to the first can't be told, so what the zone doesn't have stays until the earlier runs' zone or the whole pipeline is destroyed.
func TestZone_WhatDidNotMoveToTheZoneStays(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.zoneRun(t, "", things([]string{"node/pve", "vm/1", "bucket/x"}))
	for range 3 {
		r := e.zoneRun(t, "work", things([]string{"node/pve", "vm/9"}))
		assert.Empty(t, r.StaleEntitiesRemoved)
		assert.True(t, e.has(t, at("vm/1")))
		assert.True(t, e.has(t, at("bucket/x")))
	}
	_, err := e.service.DestroyPipeline(context.Background(), "lab")
	require.NoError(t, err)
	assert.False(t, e.has(t, at("vm/1")))
	assert.False(t, e.has(t, at("bucket/x")))
}

func TestZone_ASecondSystemLeavesTheTermsOfTheFirst(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	run := func(owner string, names ...string) {
		r, err := f.svc.StartRunAs(ctx, "glossary", "glossaryfile", "tester", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = f.svc.ProcessEntities(ReadInFull(ctx), r.RunID, []CreateAssetInput{pgTable("orders")}, nil, nil, nil, terms(names...), "glossary", "glossaryfile")
		require.NoError(t, err)
		require.NoError(t, f.svc.CompleteRun(ctx, r.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	}
	run("user:1", "Revenue")
	run("user:1/work", "Revenue", "Churn")
	run("user:1/work", "Churn")
	assert.True(t, f.live(t, "Revenue"), "the first system still has it")
	run("user:1", "Other")
	assert.False(t, f.live(t, "Revenue"))
}

// A pipeline kept in Marmot is the same owner whatever its zone, so a changed zone leaves nothing behind.
func TestZone_AKeptPipelineLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"", "home"} {
		t.Run("from "+first, func(t *testing.T) {
			e := newTrial(t)
			run := func(zone string, plain []string, zonedAssets ...string) *ProcessAssetsResponse {
				s := things(zonedAssets)
				if zone != "" {
					s = zoned(s, zone)
				}
				s.assets = append(s.assets, things(plain).assets...)
				return e.ok(t, s)
			}
			old := func(a string) string {
				if first == "" {
					return at(a)
				}
				return inZone(at(a), first)
			}
			run(first, []string{"bucket/x", "bucket/y"}, "vm/1", "vm/2", "vm/3")
			require.True(t, e.has(t, old("vm/1")))
			// vm/3 goes in the same run that changes the zone.
			run("work", []string{"bucket/x", "bucket/y"}, "vm/1", "vm/2")
			for _, a := range []string{"vm/1", "vm/2"} {
				assert.True(t, e.has(t, inZone(at(a), "work")))
			}
			assert.False(t, e.has(t, old("vm/3")))
			r := run("work", []string{"bucket/x"}, "vm/1")
			assert.Empty(t, r.Warnings)
			assert.False(t, e.has(t, inZone(at("vm/2"), "work")))
			assert.False(t, e.has(t, at("bucket/y")))
			run("work", nil, "node/a")
			var left int
			require.NoError(t, e.pool.QueryRow(context.Background(), "SELECT COUNT(*) FROM assets").Scan(&left))
			assert.Equal(t, 1, left, "only what the last run sent is left")
		})
	}
}

// One person gives a pipeline file its zone once. A run says what the runs before keep, and one empty run of the old zone, as marmot ingest --destroy --zone sends, removes what only they keep.
func TestZone_AFileSaysWhatTheEarlierZoneKeepsUntilItIsEnded(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"user:1", "user:1/home"} {
		t.Run(first, func(t *testing.T) {
			e := newTrial(t)
			plain := func(owner string, assets ...string) *ProcessAssetsResponse {
				return e.as(t, "lab", owner, things(assets), plugin.StatusCompleted)
			}
			plain(first, "bucket/x", "bucket/y")
			assert.Empty(t, plain("user:1/work", "bucket/x", "bucket/y").Warnings, "the first run may be a second zone of the same file")
			r := plain("user:1/work", "bucket/x")
			require.Len(t, r.Warnings, 1)
			assert.Contains(t, r.Warnings[0], "assets (2)")
			command := `--destroy --zone ""`
			if first != "user:1" {
				command = `--destroy --zone "home"`
			}
			assert.Contains(t, r.Warnings[0], command)
			assert.True(t, e.has(t, at("bucket/y")))

			ended := plain(first)
			assert.Equal(t, []string{at("bucket/y")}, ended.StaleEntitiesRemoved)
			assert.False(t, e.has(t, at("bucket/y")))
			assert.True(t, e.has(t, at("bucket/x")), "the new zone still has it")
			assert.Empty(t, plain("user:1/work", "bucket/x").Warnings)
		})
	}
}

func TestZone_NothingIsSaidWhenEverythingMoved(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.zoneRun(t, "", things([]string{"vm/1", "vm/2"}))
	e.zoneRun(t, "work", things([]string{"vm/1", "vm/2"}))
	assert.Empty(t, e.zoneRun(t, "work", things([]string{"vm/1"})).Warnings)
	assert.False(t, e.has(t, inZone(at("vm/2"), "work")))
}

func TestZone_ASystemStillInUseIsNotNamed(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	run := func(owner string) []string {
		return e.as(t, "lab", owner, things([]string{"bucket/" + owner[len(owner)-1:]}), plugin.StatusCompleted).Warnings
	}
	for range 3 {
		assert.Empty(t, run("user:1/a"))
		assert.Empty(t, run("user:1/b"))
	}
	assert.Empty(t, run("user:1/b"))
	assert.Empty(t, run("user:2/c"))
	assert.Empty(t, run("user:2/c"), "someone else's runs are theirs")

	_, err := e.pool.Exec(context.Background(), "UPDATE runs SET started_at = started_at - INTERVAL '40 days' WHERE owner = 'user:1/a'")
	require.NoError(t, err)
	assert.Len(t, run("user:1/b"), 1, "a zone unused for a month is named")
}

func TestZone_TermsOfAnEarlierZoneAreNamedAndEnded(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	run := func(owner string, assets []CreateAssetInput, names ...string) []string {
		r, err := f.svc.StartRunAs(ctx, "glossary", "glossaryfile", "tester", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		resp, err := f.svc.ProcessEntities(sending(ctx, assets), r.RunID, assets, nil, nil, nil, terms(names...), "glossary", "glossaryfile")
		require.NoError(t, err)
		require.NoError(t, f.svc.CompleteRun(ctx, r.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		return resp.Warnings
	}
	orders := []CreateAssetInput{pgTable("orders")}
	run("user:1", orders, "Revenue", "Churn")
	run("user:1/work", orders, "Revenue", "Churn")
	warned := run("user:1/work", orders, "Revenue")
	require.Len(t, warned, 1)
	assert.Contains(t, warned[0], "glossary terms (2)")
	run("user:1", nil)
	assert.False(t, f.live(t, "Churn"))
	assert.True(t, f.live(t, "Revenue"))
	assert.Empty(t, run("user:1/work", orders, "Revenue"))
}

// Every writer of a moved asset leaves its zone-less contribution, also one whose run did not move the asset itself.
func TestZone_AnAssetAnotherPipelineMovedGoesToo(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	run := func(pipeline, zone string, assets ...string) {
		s, owner := things(assets), "user:1"
		if zone != "" {
			s, owner = zoned(s, zone), owner+"/"+zone
		}
		e.as(t, pipeline, owner, s, plugin.StatusCompleted)
	}
	for _, zone := range []string{"", "home"} {
		run("one", zone, "vm/1", "vm/2")
		run("two", zone, "vm/1", "vm/2")
	}
	run("one", "home", "vm/1")
	run("two", "home", "vm/1")
	assert.False(t, e.has(t, inZone(at("vm/2"), "home")))
}

// A plugin's new name for an asset without a zone says nothing about whose it is.
func TestZone_ARenamedAssetTwoSystemsShareStaysWithTheOther(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.as(t, "lab", "user:1", things([]string{"bucket/x"}), plugin.StatusCompleted)
	e.as(t, "lab", "user:1/work", things([]string{"node/w", "bucket/x"}), plugin.StatusCompleted)
	renamed := things([]string{"node/w", "bucket/eu.x"})
	renamed.assets[1].PreviousMRNs = []string{at("bucket/x")}
	e.as(t, "lab", "user:1/work", renamed, plugin.StatusCompleted)
	e.as(t, "lab", "user:1/work", things([]string{"node/w"}), plugin.StatusCompleted)
	assert.True(t, e.has(t, at("bucket/eu.x")))
}

// The links and documents of a moved asset are in the earlier runs under its MRN without the zone, and still the zone's.
func TestZone_EndingTheEarlierZoneLeavesTheLinksAndDocumentsOfTheNewOne(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	full := func() sent {
		s := things([]string{"node/a", "vm/1"}, [2]string{"node/a", "vm/1"})
		s.docs = []DocumentationInput{{AssetMRN: at("vm/1"), Content: "notes", Type: "notes"}}
		return s
	}
	inHome := func() sent {
		s := zoned(full(), "home")
		s.docs = []DocumentationInput{{AssetMRN: inZone(at("vm/1"), "home"), Content: "notes", Type: "notes"}}
		return s
	}
	e.as(t, "lab", "user:1", full(), plugin.StatusCompleted)
	e.as(t, "lab", "user:1/home", inHome(), plugin.StatusCompleted)
	e.as(t, "lab", "user:1", sent{}, plugin.StatusCompleted)
	assert.True(t, e.edgeExists(t, inZone(at("node/a"), "home"), inZone(at("vm/1"), "home")))
	assert.Len(t, e.stored(t, inZone(at("vm/1"), "home")), 1)

	e.as(t, "lab", "user:1/home", zoned(things([]string{"node/a", "vm/1"}), "home"), plugin.StatusCompleted)
	assert.False(t, e.edgeExists(t, inZone(at("node/a"), "home"), inZone(at("vm/1"), "home")))
	assert.Empty(t, e.stored(t, inZone(at("vm/1"), "home")))
}

func TestZone_TheCommandIsNotOfferedWhileAPartIsUnread(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	unread := NotReadInput{Type: "vm", Reason: "The token can't list guests."}
	e.zoneRun(t, "", things([]string{"node/a", "vm/1"}))
	for range 3 {
		for _, w := range e.zoneRun(t, "home", things([]string{"node/a"}), unread).Warnings {
			assert.NotContains(t, w, "--destroy")
		}
	}
	e.zoneRun(t, "home", things([]string{"node/a", "vm/1"}))
	assert.Empty(t, e.zoneRun(t, "home", things([]string{"node/a", "vm/1"})).Warnings)
}
