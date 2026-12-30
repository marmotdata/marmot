package gitlab

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An instance that does not know the filter answers with every issue, so each one has to say that it is not confidential.
func TestConfidentialIssuesAreLeftOut(t *testing.T) {
	f := newFake(t)
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/20/issues" {
			next.ServeHTTP(w, r)
			return
		}
		assert.Equal(t, "false", r.URL.Query().Get("confidential"))
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"iid": 3, "title": "Open to all", "confidential": false},
			{"iid": 4, "title": "Hidden title", "description": "Hidden text", "confidential": true},
			{"iid": 5, "title": "Unmarked title", "description": "Unmarked text"},
		})
	})
	result := f.discover(t, nil)
	assert.Equal(t, []string{"acme/data/pipelines#3"}, names(result, "Issue"))
	assert.Empty(t, result.NotRead, "an issue left out has to leave the catalog, so it is not named as unread")
	all, err := json.Marshal(result)
	require.NoError(t, err)
	for _, hidden := range []string{"Hidden", "Unmarked"} {
		assert.NotContains(t, string(all), hidden)
	}
}

func TestGroupsPastTheProjectLimitAreNamedAsUnread(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"max_projects": 1, "include_subgroups": false, "groups": []string{"acme/data", "acme"}})
	require.Len(t, result.NotRead, 1)
	assert.True(t, strings.HasSuffix(result.NotRead[0].Under, "acme"))
	assert.Equal(t, projectType, result.NotRead[0].Type)
}

func TestAGroupEmptiedByTheProjectLimitIsUnread(t *testing.T) {
	f := newFake(t)
	config := pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken, "groups": []string{"acme"}, "max_projects": 1}
	result, err := (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), config)
	require.NoError(t, err)
	holds := map[string]bool{}
	for _, e := range result.Lineage {
		holds[e.Source] = true
	}
	var emptied []string
	for _, a := range result.Assets {
		if a.Type == groupType && !holds[*a.MRN] {
			emptied = append(emptied, *a.MRN)
		}
	}
	require.NotEmpty(t, emptied)
	var named []string
	for _, n := range result.NotRead {
		assert.Equal(t, projectType, n.Type)
		named = append(named, n.Under)
	}
	assert.ElementsMatch(t, emptied, named)
}
