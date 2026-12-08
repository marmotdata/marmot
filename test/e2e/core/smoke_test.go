//go:build e2e

// Package core holds the core journeys through Marmot's API that every release must pass, starting with the smoke test.
package core

import (
	"net/http"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// TestSmoke logs in, creates two assets and an edge between them, finds the first by search, reads its lineage, then deletes both and checks they are gone.
func TestSmoke(t *testing.T) {
	c := harness.NewClient(t)

	if c.T.AdminPassword != "" {
		tok, err := harness.Login(c.T.URL, c.T.AdminUser, c.T.AdminPassword)
		if err != nil {
			t.Fatalf("logging in as %s: %v", c.T.AdminUser, err)
		}
		if tok == "" {
			t.Fatal("login returned an empty token")
		}
		if _, err := harness.Login(c.T.URL, c.T.AdminUser, c.T.AdminPassword+"-wrong"); err == nil {
			t.Fatal("login with a wrong password succeeded")
		}
	}

	// A word that appears nowhere else, so search has exactly one asset to find.
	word := "smokeqx" + harness.UniqueName("")[1:]
	desc := "E2E smoke asset " + word
	var upstream, downstream harness.Asset
	c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{
		"name": word + "_orders", "type": "Table", "providers": []string{"E2E"}, "description": desc,
		"tags": []string{"e2e-smoke"}, "metadata": map[string]any{"owner": "e2e"},
	}, http.StatusCreated, &upstream)
	c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{
		"name": word + "_report", "type": "Dashboard", "providers": []string{"E2E"},
	}, http.StatusCreated, &downstream)
	if upstream.ID == "" || upstream.MRN == nil || downstream.MRN == nil {
		t.Fatalf("created assets have no id or MRN: %+v %+v", upstream, downstream)
	}
	t.Cleanup(func() {
		for _, id := range []string{upstream.ID, downstream.ID} {
			c.Do(t, http.MethodDelete, "/api/v1/assets/"+id, nil)
		}
	})

	got := c.Asset(t, upstream.ID)
	if got.Name == nil || *got.Name != word+"_orders" || got.Type != "Table" || got.Description == nil || *got.Description != desc {
		t.Errorf("asset read back differs: name %v type %q description %v", got.Name, got.Type, got.Description)
	}

	var search struct {
		Results []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"results"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/search"+harness.Q("q", word+"_orders", "types", "asset", "limit", "20"), nil, http.StatusOK, &search)
	found := 0
	for _, r := range search.Results {
		if r.ID == upstream.ID {
			found++
		}
	}
	if found != 1 {
		t.Errorf("search for %s found the asset %d times in %+v", word, found, search.Results)
	}

	c.JSON(t, http.MethodPost, "/api/v1/lineage/direct", map[string]any{
		"source": *upstream.MRN, "target": *downstream.MRN, "type": "DIRECT",
	}, http.StatusOK, nil)
	l := c.Lineage(t, upstream.ID, 1)
	edges := 0
	for _, e := range l.Edges {
		if e.Source == *upstream.MRN && e.Target == *downstream.MRN {
			edges++
		}
	}
	if edges != 1 {
		t.Errorf("lineage of %s has %d edges to %s, want 1: %+v", *upstream.MRN, edges, *downstream.MRN, l.Edges)
	}

	for _, id := range []string{upstream.ID, downstream.ID} {
		c.JSON(t, http.MethodDelete, "/api/v1/assets/"+id, nil, http.StatusNoContent, nil)
		if r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil); r.Status != http.StatusNotFound {
			t.Errorf("deleted asset %s still answers %d", id, r.Status)
		}
	}
	if id := c.Resolve(t, *upstream.MRN); id != "" {
		t.Errorf("deleted asset's MRN %s still resolves to %s", *upstream.MRN, id)
	}
}
