package guru

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(kind, id string) string { return "mrn://asset/" + kind + "/guru/" + id }

func assetsByMRN(t *testing.T, result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)

	// The home folder stands for the collection, the archived card and the other collection's card are left out.
	want := []string{mrnOf("collection", col1), mrnOf("folder", f1), mrnOf("folder", f2), mrnOf("folder", f3), mrnOf("card", c1), mrnOf("card", c2), mrnOf("card", c3), mrnOf("card", c5)}
	var got []string
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got)

	coll := assets[mrnOf("collection", col1)]
	assert.Equal(t, "Engineering", *coll.Name)
	assert.Equal(t, "How Engineering works", *coll.Description)
	assert.Equal(t, map[string]any{
		"collection_id": col1, "collection_type": "internal", "public_cards_enabled": true, "verification_interval_days": 90,
		"created_at": "2024-01-02T10:00:00.000+0000", "url": "https://app.getguru.com/collections/engineering",
	}, coll.Metadata)

	assert.Equal(t, map[string]any{"folder_id": f3, "collection_id": col1, "parent_folder_id": f1, "updated_at": "2026-06-01T08:00:00.000+0000", "url": "https://app.getguru.com/folders/databases"}, assets[mrnOf("folder", f3)].Metadata)
	assert.NotContains(t, assets[mrnOf("folder", f1)].Metadata, "parent_folder_id", "a folder in the home folder sits at the collection's top")

	card := assets[mrnOf("card", c1)]
	assert.Equal(t, "Restore a database", *card.Name)
	assert.Nil(t, card.Description)
	assert.Equal(t, map[string]any{
		"card_id": c1, "collection_id": col1, "folder_ids": []string{f1, f2}, "tags": []string{"databases", "runbook"},
		"verification_state": "trusted", "verification_type": "relative", "verification_interval_days": 90,
		"last_verified": "2026-10-01T09:00:00.000+0000", "next_verification": "2026-12-30T09:00:00.000+0000",
		"owner": "Ada Lovelace", "last_verified_by": "Ada Lovelace", "verifiers": []string{"Grace Hopper", "Platform experts"},
		"share_status": "team", "created_at": "2025-05-01T08:00:00.000+0000", "updated_at": "2026-11-20T09:00:00.000+0000",
		"url": "https://app.getguru.com/card/slugc1/Restore-a-database",
	}, card.Metadata)
	assert.Equal(t, "needs_verification", assets[mrnOf("card", c5)].Metadata["verification_state"])
	assert.Equal(t, "expired", assets[mrnOf("card", c5)].Metadata["verification_reason"])

	assert.Equal(t, []string{
		mrnOf("card", c1) + " REFERENCES " + mrnOf("card", c2),
		mrnOf("card", c1) + " REFERENCES " + mrnOf("card", c5),
		mrnOf("collection", col1) + " CONTAINS " + mrnOf("card", c3),
		mrnOf("collection", col1) + " CONTAINS " + mrnOf("card", c5),
		mrnOf("collection", col1) + " CONTAINS " + mrnOf("folder", f1),
		mrnOf("collection", col1) + " CONTAINS " + mrnOf("folder", f2),
		mrnOf("folder", f1) + " CONTAINS " + mrnOf("card", c1),
		mrnOf("folder", f1) + " CONTAINS " + mrnOf("folder", f3),
		mrnOf("folder", f2) + " CONTAINS " + mrnOf("card", c1),
		mrnOf("folder", f2) + " CONTAINS " + mrnOf("card", c2),
	}, edges(result))

	docs := map[string]string{}
	for _, d := range result.Documentation {
		assert.Equal(t, "Guru", d.Source)
		docs[d.MRN] = d.Content
	}
	assert.Len(t, docs, 4)
	assert.Equal(t, "## Restore a database\n\nFollow the **deploy** card: [Deploy](https://app.getguru.com/card/slugc2/Deploy), then see [the checklist](https://app.getguru.com/card/"+c5+").\n\n- Stop writes\n- Restore", docs[mrnOf("card", c1)])
	assert.Equal(t, "Run `make deploy`.", docs[mrnOf("card", c2)])

	stats := map[string]float64{}
	for _, s := range result.Statistics {
		if s.MetricName == "marmot.text.open" {
			assert.Contains(t, docs, s.AssetMRN)
			continue
		}
		assert.Equal(t, "card_count", s.MetricName)
		stats[s.AssetMRN] = s.Value
	}
	assert.Equal(t, 4.0, stats[mrnOf("collection", col1)])
	assert.Equal(t, 2.0, stats[mrnOf("folder", f1)])

	// Nothing reaching Marmot carries an email, a collection token, a picture or a collaborator.
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapGroupEmail, trapToken, trapPicture, "Eve Secret", "Alan Turing", "alert(1)", "commentCount"} {
		assert.NotContains(t, string(raw), trap)
	}
	// Discovery reads collections, the groups that may see them, folders, folder items and the unfiled cards, and never a card, a comment or a user.
	for _, p := range f.paths() {
		assert.True(t, strings.HasPrefix(p, "GET /api/v1/collections") || p == "GET /api/v1/groups" || strings.HasPrefix(p, "GET /api/v1/folders") || strings.HasPrefix(p, "GET /api/v1/search/query?"), p)
	}
}

func TestDiscoverIdempotent(t *testing.T) {
	f := newFake(t)
	src := f.source()
	cfg := f.config(map[string]any{"collections": []any{col1}})
	a, err := src.Discover(context.Background(), cfg)
	require.NoError(t, err)
	b, err := src.Discover(context.Background(), cfg)
	require.NoError(t, err)
	for i := range a.Assets {
		a.Assets[i].Sources, b.Assets[i].Sources = nil, nil
	}
	assert.Equal(t, a, b)
}

func TestDiscoverWithoutPeopleOrContent(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}, "include_people": false, "include_content": false, "include_links": false}))
	require.NoError(t, err)
	assert.Empty(t, result.Documentation)
	for _, e := range result.Lineage {
		assert.NotEqual(t, referencesEdge, e.Type)
	}
	card := assetsByMRN(t, result)[mrnOf("card", c1)]
	for _, k := range []string{"owner", "verifiers", "last_verified_by"} {
		assert.NotContains(t, card.Metadata, k)
	}
	raw, _ := json.Marshal(result)
	assert.NotContains(t, string(raw), "Lovelace")
}

func TestDiscoverAllCollections(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)
	assert.Contains(t, assets, mrnOf("collection", col2))
	// The unfiled card of the second collection now belongs to it.
	assert.Contains(t, assets, mrnOf("card", c9))
	assert.Contains(t, edges(result), mrnOf("collection", col2)+" CONTAINS "+mrnOf("card", c9))
}

func TestDiscoverFailsOnAnyRefusedRead(t *testing.T) {
	for _, path := range []string{"/api/v1/collections", "/api/v1/folders", "/api/v1/folders/" + f2 + "/items", "/api/v1/search/query"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = []int{http.StatusForbidden}
			_, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}}))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), testToken)
		})
	}
}

func TestDiscoverRetriesRateLimits(t *testing.T) {
	f := newFake(t)
	f.fail["/api/v1/collections"] = []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}}))
	require.NoError(t, err)
}

func TestDiscoverRefusesAForeignNextPage(t *testing.T) {
	f := newFake(t)
	f.nextLink = `<https://evil.example/api/v1/folders?token=p2>; rel="next-page"`
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "next page")
}

func TestDiscoverUnknownCollection(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{"99999999-9999-9999-9999-999999999999"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one the token can read")
}

func TestDiscoverMaxCards(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{col1}, "max_cards": 2}))
	require.NoError(t, err)
	n := 0
	for _, a := range result.Assets {
		if a.Type == cardType {
			n++
		}
	}
	assert.Equal(t, 2, n)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"username": testUser, "token": "x", "collections": []any{col1}})
	require.NoError(t, err)
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no token":         {"username": testUser},
		"no username":      {"token": "x"},
		"colon":            {"username": "a:b", "token": "x"},
		"bad collection":   {"username": testUser, "token": "x", "collections": []any{"../cards"}},
		"bad tools":        {"username": testUser, "token": "x", "tools": map[string]any{"edit_collections": []any{"a b"}}},
		"too many cards":   {"username": testUser, "token": "x", "max_cards": 900000},
		"negative maximum": {"username": testUser, "token": "x", "max_cards": -1},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
	cfg, err := loadConfig(pluginsdk.RawConfig{"username": " " + testUser + " ", "token": "x"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeContent && cfg.IncludeLinks && cfg.IncludePeople)
	assert.Equal(t, defaultMaxCards, cfg.MaxCards)
	assert.Equal(t, testUser, cfg.Username)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "guru", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}
