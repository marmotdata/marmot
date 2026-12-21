//go:build e2e

// Package discord runs the discord plugin through Marmot against a WireMock fake of the Discord REST API, reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting, and checks what lands against expected.json, then that a second run changes nothing, that send_message and delete_message plan and execute over the plugin protocol with fixture/toolcall only inside tools.channels, with the post the fake received carrying broken mentions, an empty allowed_mentions and the run's footer, that the message_posted trigger reports a keyword once, and that a channel Discord stops listing is removed.
package discord

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-discord")

var fx = harness.NewFixture("discord")

const host = "discord.com"

func TestDiscord(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-discord"), "discord", map[string]any{
		"token": "e2e-bot-token", "guild_id": "900000000000000001", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Discord stops listing #data-eng; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/channel/discord@" + zone + "/900000000000000001.900000000000000012"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a channel disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}

// TestDiscordEveryoneCannotView serves a server whose @everyone role lacks View Channel, where only #general lets @everyone in through an overwrite. Discord computes a channel's permissions from the @everyone role first and the overwrite second, so every other channel is hidden from @everyone, and with include_private off (the default) the plugin documents that it leaves those out.
func TestDiscordEveryoneCannotView(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	z := harness.UniqueName("e2e-discord-hidden")
	px.Load(t, fx.Path("fixture/mappings"), nil)
	px.Load(t, fx.Path("fixture/everyone-hidden"), nil)
	want := harness.LoadExpected(t, fx.Path("expected_everyone_hidden.json"), map[string]string{"ZONE": z})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-discord-hidden"), "discord", map[string]any{
		"token": "e2e-bot-token", "guild_id": "900000000000000001", "zone": z, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, run, want)
	harness.AssertCatalog(t, c, want)
}
