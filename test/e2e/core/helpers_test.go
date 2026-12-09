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

// otherAdmin creates a second user holding the admin role and returns a client that acts as them, so a test can show that something one caller holds is refused to another who has every permission. The user is deleted when the test ends.
func otherAdmin(t *testing.T, c *harness.Client, word string) *harness.Client {
	t.Helper()
	username, password := word+"-other", "E2e-"+word+"-Pw1!"
	r := c.Do(t, http.MethodPost, "/api/v1/users", map[string]any{"name": "Other " + word, "username": username, "password": password, "role_names": []string{"admin"}})
	if r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("creating a second admin: status %d: %s", r.Status, r.Body)
	}
	var u struct {
		ID string `json:"id"`
	}
	r.Decode(t, &u)
	if u.ID == "" {
		t.Fatalf("creating a second admin returned no id: %s", r.Body)
	}
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/users/"+u.ID, nil) })
	tok, err := harness.Login(c.T.URL, username, password)
	if err != nil {
		t.Fatalf("logging in as the second admin: %v", err)
	}
	// A password an admin chose has to be replaced at the first sign-in, and the change ends that first session, so carry on with the token it returns as the sign-in page does.
	other := *c
	other.Token = tok
	var changed struct {
		AccessToken string `json:"access_token"`
	}
	other.JSON(t, http.MethodPost, "/api/v1/users/update-password", map[string]any{"new_password": password + "-own"}, http.StatusOK, &changed)
	if changed.AccessToken == "" {
		t.Fatal("changing the second admin's password returned no token")
	}
	other.Token = changed.AccessToken
	return &other
}
