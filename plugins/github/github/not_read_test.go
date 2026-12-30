package github

import (
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// refuse makes the fake answer 403 to the calls that match, as it does for a login without the right.
func (f *fakeGitHub) refuse(match func(*http.Request) bool) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if match(r) {
			http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	f := childFixture(t)
	f.noGraphQL = true
	only := map[string]any{"repositories": []string{"pipelines", "website"}}
	whole := discover(t, f, only)
	assert.Empty(t, whole.NotRead, "issues turned off in website are not unread")
	parent := findAsset(whole, "acme/pipelines")

	f.refuse(func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/pulls") || strings.HasSuffix(r.URL.Path, "/branches")
	})
	result := discover(t, f, only)
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: *parent.MRN, Type: pullRequestType, Reason: "The pull requests of some repositories could not be listed. The login may lack the right to list them."})
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: *parent.MRN, Type: branchType, Reason: "The branches of some repositories could not be listed. The login may lack the right to list them."})
}

// GitHub answers 404 for a repository the token lost, as for one that is gone.
func TestANamedRepositoryTheTokenCannotSeeIsNamed(t *testing.T) {
	f := childFixture(t)
	result := discover(t, f, map[string]any{"repositories": []string{"pipelines", "payroll"}})
	assert.Equal(t, []pluginsdk.NotRead{{
		Under: "mrn://asset/repository/github/acme.payroll", Type: assetType,
		Reason: "Some repositories the pipeline names do not exist, or the token cannot see them. If one is gone, take it out of the pipeline.",
	}}, result.NotRead)
}
