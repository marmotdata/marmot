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
	e := newTrial(t)
	e.zoneRun(t, "", things([]string{"vm/1", "vm/2"}))
	e.zoneRun(t, "home", things([]string{"vm/9"}))
	e.zoneRun(t, "work", things([]string{"vm/1", "vm/2"}))
	require.True(t, e.has(t, inZone(at("vm/2"), "work")))
	e.zoneRun(t, "work", things([]string{"vm/1"}))
	assert.False(t, e.has(t, inZone(at("vm/2"), "work")))
	assert.True(t, e.has(t, inZone(at("vm/9"), "home")))
}

// Whether a pipeline was given a zone or a second system came next to the first can't be told, so what the zone doesn't have stays until the pipeline is destroyed.
func TestZone_WhatDidNotMoveToTheZoneStays(t *testing.T) {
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
	f := newGlossaryFixture(t)
	ctx := context.Background()
	run := func(owner string, names ...string) {
		r, err := f.svc.StartRunAs(ctx, "glossary", "glossaryfile", "tester", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = f.svc.ProcessEntities(ctx, r.RunID, []CreateAssetInput{pgTable("orders")}, nil, nil, nil, terms(names...), "glossary", "glossaryfile")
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

// Every writer of a moved asset leaves its zone-less contribution, also one whose run did not move the asset itself.
func TestZone_AnAssetAnotherPipelineMovedGoesToo(t *testing.T) {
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
	e := newTrial(t)
	e.as(t, "lab", "user:1", things([]string{"bucket/x"}), plugin.StatusCompleted)
	e.as(t, "lab", "user:1/work", things([]string{"node/w", "bucket/x"}), plugin.StatusCompleted)
	renamed := things([]string{"node/w", "bucket/eu.x"})
	renamed.assets[1].PreviousMRNs = []string{at("bucket/x")}
	e.as(t, "lab", "user:1/work", renamed, plugin.StatusCompleted)
	e.as(t, "lab", "user:1/work", things([]string{"node/w"}), plugin.StatusCompleted)
	assert.True(t, e.has(t, at("bucket/eu.x")))
}
