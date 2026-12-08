//go:build e2e

package core

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// uniq returns prefix followed by the current time in nanoseconds, a lowercase word that appears nowhere else in the catalog so a search or lookup finds only what the test made.
func uniq(prefix string) string {
	return prefix + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// searchResult is one row of the unified search response.
type searchResult struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Owners []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"owners"`
}

// search runs the unified search with the given query parameters and returns the ids of the results in order.
func search(t *testing.T, c *harness.Client, kv ...string) []searchResult {
	t.Helper()
	var out struct {
		Results []searchResult `json:"results"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/search"+harness.Q(kv...), nil, http.StatusOK, &out)
	return out.Results
}

func ids(rs []searchResult) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

// createAsset creates an asset through the REST API and deletes it when the test ends.
func createAsset(t *testing.T, c *harness.Client, body map[string]any) harness.Asset {
	t.Helper()
	var a harness.Asset
	c.JSON(t, http.MethodPost, "/api/v1/assets/", body, http.StatusCreated, &a)
	if a.ID == "" || a.MRN == nil {
		t.Fatalf("created asset has no id or MRN: %+v", a)
	}
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+a.ID, nil) })
	return a
}

// me returns the id and username of the identity the client acts as.
func me(t *testing.T, c *harness.Client) (string, string) {
	t.Helper()
	var u struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/users/me", nil, http.StatusOK, &u)
	if u.ID == "" {
		t.Fatal("/users/me returned no id")
	}
	return u.ID, u.Username
}
