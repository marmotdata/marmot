package azuredevops

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testOrg = "contoso"
	testPAT = "pat-e2e"
)

// fake is an in-process Azure DevOps holding one organisation: a Retail project with two repositories, a YAML and a classic pipeline, an environment, a release pipeline, a feed, a wiki and an active pull request, and a Platform project holding the shared templates repository.
type fake struct {
	t        *testing.T
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	headers  map[string]map[string]string
	status   map[string]int
	requests []string
	bodies   map[string]string
	ctypes   map[string]string
	auth     string
}

func ref(id, name string) map[string]any { return map[string]any{"id": id, "name": name} }

func list(items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"count": len(items), "value": items}
}

const (
	retailID   = "11111111-1111-4111-8111-111111111111"
	platformID = "22222222-2222-4222-8222-222222222222"
	ordersID   = "aaaaaaaa-0000-4000-8000-000000000001"
	dbtID      = "aaaaaaaa-0000-4000-8000-000000000002"
	templID    = "aaaaaaaa-0000-4000-8000-000000000003"
	wikiRepoID = "aaaaaaaa-0000-4000-8000-000000000004"
	baseSHA    = "1111111111111111111111111111111111111111"
)

const ordersYAML = `trigger:
  - main
parameters:
  - name: environment
    type: string
    default: staging
    values: [staging, production]
  - name: dryRun
    type: boolean
    default: true
  - name: steps
    type: stepList
    default: []
resources:
  repositories:
    - repository: templates
      type: git
      name: Platform/pipeline-templates
    - repository: upstream
      type: github
      name: marmotdata/marmot
      endpoint: github
    - repository: self-again
      type: git
      name: orders-service
extends:
  template: build.yml@templates
`

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, routes: map[string]any{}, headers: map[string]map[string]string{}, status: map[string]int{}, bodies: map[string]string{}, ctypes: map[string]string{},
		auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+testPAT))}
	o := "/" + testOrg
	r := o + "/Retail/_apis"
	f.routes["GET "+o+"/_apis/projects"] = list(
		map[string]any{"id": platformID, "name": "Platform", "state": "wellFormed", "visibility": "private"},
		map[string]any{"id": retailID, "name": "Retail", "state": "wellFormed", "visibility": "private"},
	)
	f.routes["GET "+o+"/_apis/projects/"+retailID] = map[string]any{
		"id": retailID, "name": "Retail", "description": "Online shop", "state": "wellFormed", "visibility": "private",
		"defaultTeam":  ref("t1", "Retail Team"),
		"capabilities": map[string]any{"processTemplate": map[string]any{"templateName": "Agile"}},
	}
	f.routes["GET "+o+"/_apis/projects/"+platformID] = map[string]any{
		"id": platformID, "name": "Platform", "state": "wellFormed", "visibility": "private", "defaultTeam": ref("t3", "Platform Team"),
	}
	f.routes["GET "+o+"/_apis/projects/"+retailID+"/teams"] = list(ref("t2", "Data Team"), ref("t1", "Retail Team"))
	f.routes["GET "+o+"/_apis/projects/"+platformID+"/teams"] = list(ref("t3", "Platform Team"))

	repo := func(id, name, branch string) map[string]any {
		return map[string]any{"id": id, "name": name, "defaultBranch": branch, "webUrl": "https://dev.azure.com/contoso/Retail/_git/" + name, "remoteUrl": "https://contoso@dev.azure.com/contoso/Retail/_git/" + name, "isDisabled": false, "project": ref(retailID, "Retail")}
	}
	f.routes["GET "+r+"/git/repositories"] = list(repo(ordersID, "orders-service", "refs/heads/main"), repo(dbtID, "dbt-models", "refs/heads/main"))
	f.routes["GET "+o+"/Platform/_apis/git/repositories"] = list(map[string]any{"id": templID, "name": "pipeline-templates", "defaultBranch": "refs/heads/main", "project": ref(platformID, "Platform")})
	f.routes["GET "+r+"/git/repositories/orders-service"] = repo(ordersID, "orders-service", "refs/heads/main")
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/items?recursionLevel=OneLevel"] = list(
		map[string]any{"path": "/", "isFolder": true}, map[string]any{"path": "/README.md", "isFolder": false}, map[string]any{"path": "/src", "isFolder": true},
	)
	f.routes["GET "+r+"/git/repositories/"+dbtID+"/items?recursionLevel=OneLevel"] = list(map[string]any{"path": "/dbt_project.yml"})
	f.routes["GET "+o+"/Platform/_apis/git/repositories/"+templID+"/items?recursionLevel=OneLevel"] = list(map[string]any{"path": "/build.yml"})
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/items?path=/README.md"] = map[string]any{"objectId": "r1", "gitObjectType": "blob", "path": "/README.md", "content": "# Orders service\n"}
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/items?path=/azure-pipelines.yml"] = map[string]any{"objectId": "y1", "gitObjectType": "blob", "path": "/azure-pipelines.yml", "content": ordersYAML}
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/items?path=/models/orders.yml"] = map[string]any{"objectId": "m1", "gitObjectType": "blob", "path": "/models/orders.yml", "content": "version: 2\nmodels:\n  - name: orders\n    description: Old text\n"}
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/items?path=/templates/build.yml"] = map[string]any{"objectId": "b1", "gitObjectType": "blob", "path": "/templates/build.yml", "content": "steps:\n  - script: make\n"}

	def := func(id int, name string, process int, yamlFile, repoID, repoName, repoType string) map[string]any {
		return map[string]any{
			"id": id, "name": name, "path": "\\", "revision": 3, "queueStatus": "enabled", "createdDate": "2026-01-02T03:04:05Z",
			"process":    map[string]any{"type": process, "yamlFilename": yamlFile},
			"repository": map[string]any{"id": repoID, "name": repoName, "type": repoType, "defaultBranch": "refs/heads/main"},
			"_links":     map[string]any{"web": map[string]any{"href": "https://dev.azure.com/contoso/Retail/_build/definition?definitionId=" + itoa(id)}},
		}
	}
	f.routes["GET "+r+"/build/definitions"] = list(
		def(8, "legacy-build", 1, "", dbtID, "dbt-models", "TfsGit"),
		def(7, "orders-ci", 2, "azure-pipelines.yml", ordersID, "orders-service", "TfsGit"),
		def(9, "docs-site", 2, "ci.yml", "marmotdata/docs", "marmotdata/docs", "GitHub"),
	)
	f.routes["GET "+r+"/build/definitions/7"] = def(7, "orders-ci", 2, "azure-pipelines.yml", ordersID, "orders-service", "TfsGit")
	f.routes["GET "+o+"/Platform/_apis/build/definitions"] = list()
	f.routes["GET "+r+"/distributedtask/environments"] = list(map[string]any{"id": 3, "name": "production", "description": "Live shop", "createdOn": "2026-01-03T00:00:00Z"})
	f.routes["GET "+o+"/Platform/_apis/distributedtask/environments"] = list()
	f.routes["GET "+r+"/distributedtask/environments/3/environmentdeploymentrecords"] = list(
		map[string]any{"definition": ref7(7, "orders-ci")}, map[string]any{"definition": ref7(7, "orders-ci")}, map[string]any{"definition": ref7(99, "gone")},
	)
	f.routes["GET "+r+"/release/definitions"] = list(map[string]any{
		"id": 1, "name": "orders-release", "path": "\\", "description": "Ships orders",
		"artifacts": []any{
			map[string]any{"type": "Build", "alias": "_orders-ci", "definitionReference": map[string]any{"definition": ref("7", "orders-ci"), "project": ref(retailID, "Retail")}},
			map[string]any{"type": "Git", "alias": "_dbt", "definitionReference": map[string]any{"definition": ref(dbtID, "dbt-models")}},
		},
		"environments": []any{map[string]any{"name": "Prod", "rank": 2}, map[string]any{"name": "QA", "rank": 1}},
	})
	f.routes["GET "+o+"/Platform/_apis/release/definitions"] = list()
	f.routes["GET "+r+"/packaging/feeds"] = list(map[string]any{"id": "f1", "name": "retail-packages", "upstreamEnabled": true, "upstreamSources": []any{map[string]any{"name": "npmjs"}}, "project": ref(retailID, "Retail")})
	f.routes["GET "+o+"/Platform/_apis/packaging/feeds"] = list()
	f.routes["GET "+o+"/_apis/packaging/feeds"] = list(
		map[string]any{"id": "f0", "name": "shared-npm", "upstreamEnabled": false},
		map[string]any{"id": "f1", "name": "retail-packages", "project": ref(retailID, "Retail")},
	)
	f.routes["GET "+r+"/wiki/wikis"] = list(map[string]any{"id": "w1", "name": "Retail.wiki", "type": "projectWiki", "repositoryId": wikiRepoID, "remoteUrl": "https://dev.azure.com/contoso/Retail/_wiki/wikis/Retail.wiki"})
	f.routes["GET "+o+"/Platform/_apis/wiki/wikis"] = list()
	f.routes["GET "+r+"/wiki/wikis/w1/pages?recursionLevel=full"] = map[string]any{"id": 1, "path": "/", "subPages": []any{
		map[string]any{"id": 3, "path": "/Runbooks", "order": 1},
		map[string]any{"id": 2, "path": "/Onboarding", "order": 0, "subPages": []any{map[string]any{"id": 4, "path": "/Onboarding/Setup", "order": 0}}},
	}}
	page := func(id int, path, content string) map[string]any {
		return map[string]any{"id": id, "path": path, "content": content}
	}
	f.routes["GET "+r+"/wiki/wikis/w1/pages?path=/Onboarding"] = page(2, "/Onboarding", "Start here")
	f.routes["GET "+r+"/wiki/wikis/w1/pages?path=/Onboarding/Setup"] = page(4, "/Onboarding/Setup", "Install things")
	f.routes["GET "+r+"/wiki/wikis/w1/pages?path=/Runbooks"] = page(3, "/Runbooks", "")
	pr := map[string]any{
		"pullRequestId": 12, "status": "active", "title": "Add refunds", "description": "Adds a refunds table", "isDraft": false,
		"createdBy": map[string]any{"id": "u1", "displayName": "Ada"}, "creationDate": "2026-02-01T00:00:00Z",
		"sourceRefName": "refs/heads/feature/refunds", "targetRefName": "refs/heads/main", "mergeStatus": "succeeded",
		"repository":            map[string]any{"id": ordersID, "name": "orders-service", "project": ref(retailID, "Retail")},
		"reviewers":             []any{map[string]any{"displayName": "Grace", "vote": 10}},
		"labels":                []any{map[string]any{"name": "data", "active": true}, map[string]any{"name": "old", "active": false}},
		"lastMergeSourceCommit": map[string]any{"commitId": "2222222222222222222222222222222222222222"},
	}
	f.routes["GET "+r+"/git/pullrequests"] = list(pr)
	f.routes["GET "+o+"/Platform/_apis/git/pullrequests"] = list()
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/pullrequests/12"] = pr
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/refs?filter=heads/main"] = list(map[string]any{"name": "refs/heads/main", "objectId": baseSHA}, map[string]any{"name": "refs/heads/main-old", "objectId": "x"})
	f.routes["GET "+r+"/git/repositories/"+ordersID+"/refs"] = list()
	f.routes["GET "+o+"/_apis/connectionData"] = map[string]any{"authenticatedUser": map[string]any{"id": "marmot-sp"}}

	f.limit(retailID)
	f.limit(platformID)

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

const (
	readersGroup      = "Microsoft.TeamFoundation.Identity;S-1-9-1-3"
	contributorsGroup = "Microsoft.TeamFoundation.Identity;S-1-9-1-4"
	aclRoute          = "GET /" + testOrg + "/_apis/accesscontrollists/" + gitNamespace
)

func ace(who string, allow, deny int) map[string]any {
	return map[string]any{"descriptor": who, "allow": allow, "deny": deny}
}

// acl is an access control list as Azure DevOps answers with it.
func acl(token string, inherits bool, aces ...map[string]any) map[string]any {
	byWho := map[string]any{}
	for _, a := range aces {
		byWho[a["descriptor"].(string)] = a
	}
	return map[string]any{"inheritPermissions": inherits, "token": token, "acesDictionary": byWho}
}

// limit sets the access lists of a project's repositories besides its own, which lets readers and contributors in.
func (f *fake) limit(projectID string, repos ...any) {
	own := acl("repoV2/"+projectID, true, ace(readersGroup, 2, 0), ace(contributorsGroup, 16502, 0))
	f.routes[aclRoute+"?token=repoV2/"+projectID] = list(append([]any{own}, repos...)...)
}

// onlySome is the access list of a repository that readers may not read.
func onlySome(projectID, repoID string) map[string]any {
	return acl("repoV2/"+projectID+"/"+repoID, true, ace(readersGroup, 0, 2))
}

func ref7(id int, name string) map[string]any { return map[string]any{"id": id, "name": name} }

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// serve answers from routes, keyed by method and path, or by method, path and the one query parameter that tells two calls on one path apart.
func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, key+"?"+r.URL.RawQuery)
	if len(body) > 0 {
		f.bodies[key] = string(body)
		f.ctypes[key] = r.Header.Get("Content-Type")
	}
	if strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"entra-token","expires_in":3600,"token_type":"Bearer"}`))
		return
	}
	if r.URL.Query().Get("api-version") != apiVersion {
		f.t.Errorf("%s asks for api-version %q", key, r.URL.Query().Get("api-version"))
	}
	if got := r.Header.Get("Authorization"); got != f.auth {
		w.WriteHeader(http.StatusNonAuthoritativeInfo)
		_, _ = w.Write([]byte("<html>sign in</html>"))
		return
	}
	var found any
	var ok bool
	for _, q := range []string{"path", "recursionLevel", "filter", "token"} {
		if v := r.URL.Query().Get(q); v != "" {
			if found, ok = f.routes[key+"?"+q+"="+v]; ok {
				key += "?" + q + "=" + v
				break
			}
		}
	}
	if !ok {
		found, ok = f.routes[key]
	}
	if st, has := f.status[key]; has {
		w.WriteHeader(st)
		_, _ = w.Write([]byte(`{"message":"injected failure","typeKey":"Injected"}`))
		return
	}
	if !ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"not found","typeKey":"NotFound"}`))
		return
	}
	for k, v := range f.headers[key] {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(found)
}

func (f *fake) source() *Source {
	ep := endpoints{core: f.srv.URL, release: f.srv.URL, feeds: f.srv.URL, login: f.srv.URL}
	return &Source{ep: &ep, env: map[string]string{}}
}

func (f *fake) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "include_releases": true, "include_feeds": true, "tags": []any{"ado"}}
}

// calledWith reports whether a request starting with prefix carried every one of parts in its query.
func (f *fake) calledWith(prefix string, parts ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if !strings.HasPrefix(r, prefix) {
			continue
		}
		all := true
		for _, p := range parts {
			if !strings.Contains(r, p) {
				all = false
			}
		}
		if all {
			return true
		}
	}
	return false
}
