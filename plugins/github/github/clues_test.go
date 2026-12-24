package github

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // G505: fake object ids
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain keeps what the tests remember between runs out of the user's own cache folder.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "marmot-github-test-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("XDG_CACHE_HOME", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// clueHub is a GitHub that knows only what clues need, so that hundreds of repositories cost a test nothing but the calls it counts.
type clueHub struct {
	mu      sync.Mutex
	repos   []*clueRepo
	calls   []string
	delay   time.Duration
	left    int
	limit   int
	noQL    bool
	refuse  bool
	refused func(path string) bool
	cut     bool
	padding int
}

type clueRepo struct {
	name   string
	files  map[string]string
	pushed time.Time
	meta   map[string]any
}

func blobID(text string) string {
	sum := sha1.Sum([]byte(text)) //nolint:gosec // G401: a fake object id
	return hex.EncodeToString(sum[:])
}

var askedFile = regexp.MustCompile(`f(\d+):object\(oid:"([0-9a-f]+)"\)`)

func (h *clueHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	h.calls = append(h.calls, req.Method+" "+req.URL.Path)
	if h.limit > 0 {
		h.left--
		w.Header().Set("X-RateLimit-Limit", fmt.Sprint(h.limit))
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprint(h.left))
	}
	delay := h.delay
	h.mu.Unlock()
	time.Sleep(delay)

	path := req.URL.Path
	if h.refused != nil && h.refused(path) {
		fail(w, http.StatusBadGateway, "bad gateway")
		return
	}
	var repo *clueRepo
	if parts := strings.Split(path, "/"); len(parts) > 3 && parts[1] == "repos" {
		repo = h.repo(parts[3])
	}
	switch {
	case path == "/users/acme":
		writeJSON(w, 200, map[string]any{"login": "acme", "type": "Organization"})
	case path == "/orgs/acme/repos", path == "/installation/repositories":
		var page, size int
		_, _ = fmt.Sscan(req.URL.Query().Get("page"), &page)
		_, _ = fmt.Sscan(req.URL.Query().Get("per_page"), &size)
		page = max(page, 1)
		list := []map[string]any{}
		for _, r := range h.repos[min((page-1)*size, len(h.repos)):min(page*size, len(h.repos))] {
			m := map[string]any{"node_id": "R_" + r.name, "name": r.name, "owner": map[string]any{"login": "acme"}, "default_branch": "main", "pushed_at": r.pushed}
			for k, v := range r.meta {
				m[k] = v
			}
			list = append(list, m)
		}
		if page*size < len(h.repos) {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/orgs/acme/repos?per_page=%d&page=%d>; rel="next"`, req.Host, size, page+1))
		}
		if path == "/installation/repositories" {
			writeJSON(w, 200, map[string]any{"total_count": len(h.repos), "repositories": list})
			return
		}
		writeJSON(w, 200, list)
	case path == "/graphql":
		h.query(w, req)
	case repo != nil && strings.Contains(path, "/git/trees/"):
		if h.refuse {
			fail(w, http.StatusForbidden, "Resource not accessible by personal access token")
			return
		}
		if h.padding > 0 {
			writeJSON(w, 200, map[string]any{"tree": []any{}, "padding": strings.Repeat("x", h.padding)})
			return
		}
		if repo.files == nil {
			fail(w, http.StatusConflict, "Git Repository is empty.")
			return
		}
		entries := []map[string]any{}
		recursive := req.URL.Query().Has("recursive")
		for name, text := range repo.files {
			if (recursive && h.cut) || (!recursive && strings.Contains(name, "/")) {
				continue
			}
			mode := "100644"
			if target, ok := strings.CutPrefix(text, "symlink:"); ok {
				mode, text = "120000", target
			}
			entries = append(entries, map[string]any{"path": name, "mode": mode, "type": "blob", "sha": blobID(text), "size": len(text)})
		}
		writeJSON(w, 200, map[string]any{"tree": entries, "truncated": recursive && h.cut})
	case repo != nil && strings.Contains(path, "/git/blobs/"):
		for _, text := range repo.files {
			if blobID(text) == filepath.Base(path) {
				writeJSON(w, 200, map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(text))})
				return
			}
		}
		fail(w, 404, "Not Found")
	default:
		fail(w, 404, "Not Found")
	}
}

func (h *clueHub) query(w http.ResponseWriter, req *http.Request) {
	if h.noQL {
		fail(w, 404, "Not Found")
		return
	}
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.NewDecoder(req.Body).Decode(&body)
	if ids, ok := body.Variables["ids"].([]any); ok {
		nodes := []any{}
		for _, id := range ids {
			nodes = append(nodes, map[string]any{"id": id, "name": strings.TrimPrefix(id.(string), "R_")})
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"nodes": nodes}})
		return
	}
	data := map[string]any{}
	for _, part := range strings.Split(body.Query, "}} }} ") {
		alias := regexp.MustCompile(`(r\d+):node`).FindStringSubmatch(part)
		if alias == nil {
			continue
		}
		repo := h.repo(strings.TrimPrefix(body.Variables[alias[1]].(string), "R_"))
		found := map[string]any{}
		for _, m := range askedFile.FindAllStringSubmatch(part, -1) {
			found["f"+m[1]] = nil
			for _, text := range repo.files {
				if blobID(text) == m[2] {
					found["f"+m[1]] = map[string]any{"text": text, "isBinary": false, "isTruncated": false}
				}
			}
		}
		data[alias[1]] = found
	}
	writeJSON(w, 200, map[string]any{"data": data})
}

func (h *clueHub) repo(name string) *clueRepo {
	for _, r := range h.repos {
		if r.name == name {
			return r
		}
	}
	return nil
}

func (h *clueHub) add(name string, files map[string]string) *clueRepo {
	r := &clueRepo{name: name, files: files, pushed: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(len(h.repos)) * time.Minute)}
	h.repos = append(h.repos, r)
	return r
}

// fileCalls counts the calls made for clues, and forgets them.
func (h *clueHub) fileCalls() (trees, blobs, total int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.calls {
		if strings.Contains(c, "/git/trees/") {
			trees++
		}
		if strings.Contains(c, "/git/blobs/") {
			blobs++
		}
	}
	total = len(h.calls)
	h.calls = nil
	return trees, blobs, total
}

func newClueHub(t testing.TB) (*clueHub, pluginsdk.RawConfig) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	h := &clueHub{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return h, pluginsdk.RawConfig{"owner": "acme", "token": testToken, "base_url": srv.URL,
		"include_branches": false, "include_pull_requests": false, "include_issues": false, "include_readme": false, "include_codeowners": false}
}

// discovered runs discovery and returns each repository's metadata.
func discovered(t testing.TB, config pluginsdk.RawConfig) map[string]map[string]any {
	t.Helper()
	result, err := (&Source{}).Discover(t.Context(), config)
	require.NoError(t, err)
	out := map[string]map[string]any{}
	for _, a := range result.Assets {
		out[a.Metadata["repository"].(string)] = a.Metadata
	}
	return out
}

func cluesOf(metadata map[string]any) []string {
	var out []string
	clues, _ := metadata[cluesKey].([]clue)
	for _, c := range clues {
		out = append(out, c.Kind+" "+c.Value+" "+c.SeenIn)
	}
	slices.Sort(out)
	return out
}

func TestARepositorySaysWhatItUses(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{
		"README.md": "postgres://admin:hunter22@db.acme.com",
		"docker-compose.yml": `
x-db: &db
  image: postgres:${PG:-16}@sha256:` + strings.Repeat("a", 64) + `
  environment:
    POSTGRES_PASSWORD: hunter22
services:
  db:
    <<: *db
    ports: ["127.0.0.1:${PORT:-5433}:5432"]
  cache:
    image: redis
    ports: [{target: 6379, published: 6380}, 9999]
  app:
    build: .
    image: acme/shop
`,
		"infra/main.tf": `
terraform {
  required_providers {
    snowflake = { source = "Snowflake-Labs/snowflake" }
  }
}
provider "aws" {
  access_key = "AKIAIOSFODNN7EXAMPLE"
}
# resource "aws_redshift_cluster" "old" {}
/* resource "aws_sqs_queue" "old" {} */
resource "aws_db_instance" "main" {
  password = "hunter22"
  user_data = <<-EOT
    resource "aws_msk_cluster" "text" {
  EOT
}
resource "aws_s3_object" "o" {
  source = "files/hunter22"
}`,
		"dbt/dbt_project.yml": "name: shop_analytics\nprofile: hunter22\n",
		"dbt/profiles.yml": `
shop:
  target: prod
  outputs:
    prod: {type: snowflake, account: ab12345.eu-west-1, user: admin, password: hunter22, database: ANALYTICS}
    dev: {type: postgres, host: "{{ env_var('HOST') }}", pass: hunter22}
`,
		".env.example":       "DATABASE_URL=postgres://admin:hunter22@db.acme.com:5432/shop\nLOG_LEVEL=info\nSNOWFLAKE_PASSWORD=hunter22\n",
		".env":               "KAFKA_URL=kafka://kafka.acme.com\n",
		"chart/Chart.yaml":   "name: shop\ndependencies:\n  - name: rabbitmq\n    repository: https://admin:hunter22@charts.acme.com\n",
		"package.json":       `{"dependencies": {"pg": "1", "left-pad": "1"}, "devDependencies": {"mysql2": "1"}}`,
		"vendor/compose.yml": "services: {x: {image: mongo}}",
	})
	got := cluesOf(discovered(t, config)["shop"])
	assert.Equal(t, []string{
		"chart rabbitmq chart/Chart.yaml",
		"dbt_adapter postgres dbt/profiles.yml",
		"dbt_adapter snowflake dbt/profiles.yml",
		"dbt_project shop_analytics dbt/dbt_project.yml",
		"driver pg package.json",
		"env DATABASE_URL .env.example",
		"env SNOWFLAKE_PASSWORD .env.example",
		"file Chart.yaml chart/Chart.yaml",
		"file dbt_project.yml dbt/dbt_project.yml",
		"image postgres docker-compose.yml",
		"image redis docker-compose.yml",
		"port 5433:5432/tcp docker-compose.yml",
		"port 6380:6379/tcp docker-compose.yml",
		"terraform_provider aws infra/main.tf",
		"terraform_provider snowflake infra/main.tf",
		"terraform_resource aws_db_instance infra/main.tf",
		"terraform_resource aws_s3_object infra/main.tf",
		"url postgres:// .env.example",
		"url snowflake://ab12345.eu-west-1 dbt/profiles.yml",
	}, got)
	trees, blobs, _ := h.fileCalls()
	assert.Equal(t, []int{1, 0}, []int{trees, blobs})
}

func TestComposeCluesNameTheirService(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": `
services:
  main: {image: postgres, ports: ["5433:5432"]}
  replica: {image: postgres}
  ` + planted[3] + `: {image: redis}
`})
	assert.ElementsMatch(t, []clue{
		{clueImage, "postgres", "compose.yaml", "main"},
		{cluePort, "5433:5432/tcp", "compose.yaml", "main"},
		{clueImage, "postgres", "compose.yaml", "replica"},
		{clueImage, "redis", "compose.yaml", ""},
	}, discovered(t, config)["shop"][cluesKey])
}

func TestAnUnchangedRepositoryCostsNoCallAndKeepsItsClues(t *testing.T) {
	h, config := newClueHub(t)
	r := h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	h.add("empty", nil)
	h.add("old", map[string]string{"compose.yaml": "services: {db: {image: mongo}}"}).meta = map[string]any{"archived": true}
	h.add("forked", map[string]string{"compose.yaml": "services: {db: {image: mongo}}"}).meta = map[string]any{"fork": true}
	config["include_archived"] = true

	want := []string{"image postgres compose.yaml"}
	got := discovered(t, config)
	assert.Equal(t, want, cluesOf(got["shop"]))
	assert.NotContains(t, got["old"], cluesKey)
	assert.NotContains(t, got["forked"], cluesKey)
	trees, _, _ := h.fileCalls()
	assert.Equal(t, 2, trees)

	assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
	trees, blobs, _ := h.fileCalls()
	assert.Zero(t, trees+blobs)

	r.files, r.pushed = map[string]string{"compose.yaml": "services: {db: {image: mysql}}"}, r.pushed.Add(time.Hour)
	assert.Equal(t, []string{"image mysql compose.yaml"}, cluesOf(discovered(t, config)["shop"]))
	trees, _, _ = h.fileCalls()
	assert.Equal(t, 1, trees)

	// Another token is given nothing the first one read.
	config["token"] = testToken + "2"
	discovered(t, config)
	trees, _, _ = h.fileCalls()
	assert.Equal(t, 2, trees)
}

func TestFilesThatCannotBeReadChangeNothingElse(t *testing.T) {
	h, config := newClueHub(t)
	var repos []*clueRepo
	for i := range 40 {
		repos = append(repos, h.add(fmt.Sprintf("r%d", i), map[string]string{"compose.yaml": "services: {db: {image: postgres}}"}))
	}
	h.refuse = true
	got := discovered(t, config)
	require.Len(t, got, 40)
	assert.Equal(t, true, got["r0"][cluesUnreadKey], "not asked yet")
	assert.NotContains(t, got["r39"], cluesUnreadKey, "it was asked, and there is nothing to wait for")
	trees, _, _ := h.fileCalls()
	assert.LessOrEqual(t, trees, maxRefused+clueWorkers, "a token that may not read is not asked 40 times")

	h.refuse = false
	h.refused = func(path string) bool { return strings.Contains(path, "/r7/git/") }
	got = discovered(t, config)
	assert.Equal(t, true, got["r7"][cluesUnreadKey])
	assert.Len(t, cluesOf(got["r8"]), 1)

	// A repository read before keeps what is known of it, and is tried again until it is read.
	h.refused = nil
	discovered(t, config)
	repos[7].pushed = repos[7].pushed.Add(100 * time.Hour)
	repos[7].files = map[string]string{"compose.yaml": "services: {db: {image: mysql}}"}
	h.refused = func(path string) bool { return strings.Contains(path, "/r7/git/") }
	assert.Equal(t, []string{"image postgres compose.yaml"}, cluesOf(discovered(t, config)["r7"]))
	h.refused = nil
	assert.Equal(t, []string{"image mysql compose.yaml"}, cluesOf(discovered(t, config)["r7"]))
}

func TestARefusalFollowedByAnErrorIsNoAnswer(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	h.refuse = true
	assert.NotContains(t, discovered(t, config)["shop"], cluesUnreadKey)
	h.refused = func(path string) bool { return strings.Contains(path, "/shop/git/") }
	assert.Equal(t, true, discovered(t, config)["shop"][cluesUnreadKey])
}

func TestARepositoryNeverReadStaysMarkedUntilItIs(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	h.refused = func(path string) bool { return strings.Contains(path, "/shop/git/") }
	for range 3 {
		assert.Equal(t, true, discovered(t, config)["shop"][cluesUnreadKey])
	}
	h.refused = nil
	got := discovered(t, config)["shop"]
	assert.NotContains(t, got, cluesUnreadKey)
	assert.NotEmpty(t, cluesOf(got))
}

func TestReadingStopsBeforeTheRateLimitAndGoesOnNextTime(t *testing.T) {
	h, config := newClueHub(t)
	for i := range 100 {
		h.add(fmt.Sprintf("r%d", i), map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	}
	h.limit, h.left = 100, 62
	got := discovered(t, config)
	assert.GreaterOrEqual(t, h.left, 100/5-clueWorkers-1)
	read := func(got map[string]map[string]any) (n int) {
		for _, m := range got {
			n += len(cluesOf(m))
		}
		return n
	}
	first := read(got)
	assert.Positive(t, first)
	assert.Less(t, first, 100)
	assert.Equal(t, true, got["r0"][cluesUnreadKey], "the least recently pushed waits")
	h.left = 5000
	h.limit = 5000
	assert.Equal(t, 100, read(discovered(t, config)))
}

func TestReadingEndsWhenItsTimeIsUp(t *testing.T) {
	h, config := newClueHub(t)
	for i := range 30 {
		h.add(fmt.Sprintf("r%d", i), map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	}
	h.delay = 20 * time.Millisecond
	defer func(d time.Duration) { clueTime = d }(clueTime)
	clueTime = 50 * time.Millisecond
	started := time.Now()
	assert.Len(t, discovered(t, config), 30)
	assert.Less(t, time.Since(started), 5*time.Second)
}

func TestWithoutGraphQLFilesAreReadOneByOne(t *testing.T) {
	h, config := newClueHub(t)
	files := map[string]string{"compose.yaml": "services: {db: {image: postgres}}"}
	for i := range 30 {
		files[fmt.Sprintf("m%d/main.tf", i)] = fmt.Sprintf("resource \"aws_db_instance\" \"x%d\" {}", i)
		files[fmt.Sprintf("m%d/compose.yaml", i)] = fmt.Sprintf("services: {db: {image: mysql}} # %d", i)
		files[fmt.Sprintf("m%d/package.json", i)] = fmt.Sprintf(`{"name": "%d"}`, i)
	}
	h.add("mono", files)
	h.noQL = true
	assert.NotEmpty(t, cluesOf(discovered(t, config)["mono"]))
	_, blobs, _ := h.fileCalls()
	assert.LessOrEqual(t, blobs, maxClueFiles)
}

func TestAListCutShortStillHasTheFolderAtTheTop(t *testing.T) {
	h, config := newClueHub(t)
	h.add("huge", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	h.cut = true
	assert.Equal(t, []string{"image postgres compose.yaml"}, cluesOf(discovered(t, config)["huge"]))
	trees, _, _ := h.fileCalls()
	assert.Equal(t, 2, trees)
}

func TestTheSwitchIsOnUnlessTurnedOff(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	c, err := loadConfig(config)
	require.NoError(t, err)
	assert.True(t, c.FindSources)
	config["find_sources"] = false
	assert.NotContains(t, discovered(t, config)["shop"], cluesKey)
	trees, blobs, _ := h.fileCalls()
	assert.Zero(t, trees+blobs)
}

// None of these may leave the plugin in any form: not in the result, the logs or the file it keeps.
var planted = []string{"hunter22", "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY", "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
	"9f86d081884c7d659a2feaa0c55ad015", "3f2504e0-4f89-11d3-9a0c-0305e82c3301", "Zm9vYmFyYmF6cXV4MTIz", "sk_live_4eC39HqLyjWDarjtT1zdp7dc"}

func TestNoSecretLeavesThePlugin(t *testing.T) {
	h, config := newClueHub(t)
	var out bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&out).Level(zerolog.TraceLevel)
	t.Cleanup(func() { log.Logger = old })
	for i, s := range planted {
		// Nobody can tell a password that is a plain word from the name of a host or a folder.
		name := s
		if s == "hunter22" {
			name = "x"
		}
		h.add(fmt.Sprintf("r%d", i), map[string]string{
			".env.example": strings.Join([]string{
				"DATABASE_URL=postgres://u:" + s + "@db.acme.com/x", "DATABASE_URL=postgres://u:" + s + "/y@db.acme.com/x", "DATABASE_URL=postgres://" + s + ".a@b/c@db.acme.com",
				"REDIS_URL=redis://:" + s, "REDIS_URL=redis://" + s, "REDIS_URL=redis://" + s + "@", "MONGO_URL=mongodb://u:p#" + s + "@h.acme.com", "X_URL=https://" + name + ".acme.com/",
				"API_URL=https://api.acme.com/hook/" + s + "?token=" + s, "JDBC_URL=jdbc:sqlserver://db.acme.com:1433;password=" + s, "DB_HOST=" + s, s + "=1", "SLACK_WEBHOOK=https://" + s + ".slack.com",
				"DATABASE_URL=" + s + "://db.acme.com", "DATABASE_URL=postgres://u%3A" + s + "%40db.acme.com", "DATABASE_URL=postgres://u:x@" + s,
			}, "\n"),
			"docker-compose.yml":   "services:\n  a: {image: \"u:" + s + "@registry.acme.com/x\", ports: [\"" + s + ":5432\"]}\n  b: {image: \"postgres:" + s + "\"}\n  c: {image: \"${X:-" + s + "@x}/y\", environment: {P: " + s + "}}\n",
			"profiles.yml":         "p:\n  outputs:\n    a: {type: postgres, host: \"u:" + s + "@db.acme.com\", port: " + s + ", dbname: \"x " + s + "\"}\n    b: {type: \"" + s + " x\", token: " + s + "}\n",
			"dbt_project.yml":      "name: 'x " + s + "'\nvars: {key: " + s + "}\n",
			"broken/compose.yml":   "services: {a: {image: " + s + "\n  " + s + ": [",
			"main.tf":              "provider \"aws\" {\n secret_key = \"" + s + "\"\n}\nresource \"aws_db_instance\" \"" + s + "\" {\n password = \"" + s + "\" }\nmodule \"x\" { source = \"git/" + s + "\" }",
			"Chart.yaml":           "dependencies: [{name: 'x:" + s + "', repository: 'https://u:" + s + "@charts.acme.com'}]",
			"package.json":         `{"dependencies": {"pg": "https://u:` + s + `@npm.acme.com", "` + s + `": "1"}}`,
			".npmrc":               "//registry/:_authToken=" + s,
			name + "/compose.yaml": "services: {a: {image: postgres}}",
		})
	}
	result, err := (&Source{}).Discover(t.Context(), config)
	require.NoError(t, err)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	everything := string(data) + out.String()
	cache := os.DirFS(os.Getenv("XDG_CACHE_HOME"))
	require.NoError(t, fs.WalkDir(cache, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			kept, _ := fs.ReadFile(cache, path)
			everything += string(kept)
			info, _ := d.Info()
			assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
		}
		return err
	}))
	require.Contains(t, everything, `"kind":"image","value":"postgres"`)
	for _, s := range planted {
		assert.NotContains(t, strings.ToLower(everything), strings.ToLower(s))
	}
}

// Files made to hang or blow up a parser are done with at once.
func TestHostileFiles(t *testing.T) {
	bomb := "a0: &a0 {image: postgres}\n"
	for i := 1; i < 60; i++ {
		bomb += fmt.Sprintf("a%d: &a%d {<<: [%s]}\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 100), ", "))
	}
	bomb += "services: {x: *a59, y: {image: mysql}}\n"
	nested := maxClueFileBytes - 100
	files := map[string]string{
		"aliases":         bomb,
		"self":            "services: &s {a: *s, b: {<<: *s}}",
		"flow":            strings.Repeat("[", nested),
		"maps":            strings.Repeat("{a: ", nested/4),
		"sequences":       strings.Repeat("- ", nested/2),
		"keys":            strings.Repeat("? ", nested/2),
		"indent":          deepBlock(480),
		"long line":       "services: " + strings.Repeat("x", nested),
		"comments":        strings.Repeat("#\n", nested/2),
		"commented items": "services:\n" + strings.Repeat("  # x\n  - a\n", nested/12),
		"many keys":       "services:\n" + strings.Repeat("  a: {image: b}\n", nested/16),
		"documents":       strings.Repeat("---\n", nested/4),
		"quotes":          strings.Repeat("\"", nested),
		"anchors":         strings.Repeat("&a ", nested/3),
		"tags":            "services: !!binary " + strings.Repeat("!a ", nested/3),
		"merge":           "a: &a\n  <<: [" + strings.TrimSuffix(strings.Repeat("{}, ", 20000), ", ") + "]\nservices: {x: *a}",
		"block scalar":    "services: |\n" + strings.Repeat("  x\n", nested/4),
		"json":            strings.Repeat(`{"dependencies":`, nested/16),
		"tf":              strings.Repeat(`resource "a_b" "c" { /* `, nested/24),
		"tf quotes":       strings.Repeat(`"\`, nested/2),
		"xml":             strings.Repeat("<dependency><artifactId>", nested/24),
		"xml comments":    strings.Repeat("<!--", nested/4),
	}
	for name, text := range files {
		require.LessOrEqual(t, len(text), maxClueFileBytes, name)
		for i := range clueReaders {
			started := time.Now()
			readClues(pickedFile{treeEntry{Path: "x"}, &clueReaders[i]}, text)
			assert.Less(t, time.Since(started), 2*time.Second, "%s read as %s", name, clueReaders[i].name)
		}
	}
}

func deepBlock(depth int) string {
	var b strings.Builder
	for i := range depth {
		b.WriteString(strings.Repeat(" ", i) + "a:\n")
	}
	return b.String()
}

func TestOnlyTheSchemeOfAURLIsKept(t *testing.T) {
	for raw, want := range map[string]string{
		"postgres://u:p@db.acme.com:5432/x":       "postgres://",
		"postgresql+psycopg2://u:p@db.acme.com/x": "postgresql://",
		"mongodb+srv://u:p@shop.mongodb.net/x":    "mongodb://",
		"jdbc:sqlserver://db.acme.com;password=p": "sqlserver://",
		"redis://":               "redis://",
		"https://api.acme.com":   "",
		"hunter22://db.acme.com": "",
		"db.acme.com":            "",
		"x postgres://db":        "",
	} {
		assert.Equal(t, want, schemeOf(raw), raw)
	}
}

// cacheFiles are the names of the files the plugin remembers its runs in.
func cacheFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(os.Getenv("XDG_CACHE_HOME"), "marmot-plugin-github", "*"))
	require.NoError(t, err)
	return files
}

// A connected pipeline gets another token each run, and must still know what it read before.
func TestAConnectedPipelineRemembersWhatItRead(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"}).meta = map[string]any{"private": true}
	config = handedOver(config)
	config["include_private"], config["find_sources"] = false, true
	want := []string{"image postgres compose.yaml"}
	for run := range 3 {
		config["token"] = fmt.Sprintf("%s-%d", testInstallationToken, run)
		assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
		trees, _, _ := h.fileCalls()
		assert.Equal(t, run == 0, trees == 1, "run %d made %d lists", run, trees)
		assert.Len(t, cacheFiles(t), 1)
	}
	config["app_slug"] = "another-app"
	discovered(t, config)
	assert.Len(t, cacheFiles(t), 2, "another App is given nothing the first one read")

	// Without the App's name nothing tells this token from the next.
	delete(config, "app_slug")
	config["include_private"] = true
	assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
	assert.Len(t, cacheFiles(t), 2)
}

func TestAPipelineFromBeforeTheSettingReadsOnlyPublicRepositories(t *testing.T) {
	h, config := newClueHub(t)
	compose := map[string]string{"compose.yaml": "services: {db: {image: postgres}}"}
	h.add("open", compose)
	h.add("closed", compose).meta = map[string]any{"private": true}
	h.add("internal", compose).meta = map[string]any{"visibility": "internal"}
	config["include_private"] = true
	for _, connected := range []bool{false, true} {
		if connected {
			config = handedOver(config)
			config["include_private"] = false
		}
		got := discovered(t, config)
		require.Len(t, got, 3)
		assert.NotEmpty(t, cluesOf(got["open"]))
		for _, name := range []string{"closed", "internal"} {
			assert.NotContains(t, got[name], cluesKey)
			assert.NotContains(t, got[name], cluesUnreadKey)
		}
		trees, _, _ := h.fileCalls()
		assert.Equal(t, 1, trees)
	}
	config["find_sources"] = true
	got := discovered(t, config)
	assert.NotEmpty(t, cluesOf(got["closed"]))
	assert.NotEmpty(t, cluesOf(got["internal"]))
}

func TestWhatTheTokenMayNoLongerReadIsNotShown(t *testing.T) {
	h, config := newClueHub(t)
	r := h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	require.NotEmpty(t, cluesOf(discovered(t, config)["shop"]))
	r.pushed = r.pushed.Add(time.Hour)
	h.refuse = true
	got := discovered(t, config)["shop"]
	assert.NotContains(t, got, cluesKey)
	files := cacheFiles(t)
	require.Len(t, files, 1)
	kept, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.NotContains(t, string(kept), "postgres")
	h.refuse = false
	assert.NotEmpty(t, cluesOf(discovered(t, config)["shop"]))
}

func TestTheFileIsKeptOnlyWhileItIsOfUse(t *testing.T) {
	h, config := newClueHub(t)
	discovered(t, config)
	assert.Empty(t, cacheFiles(t), "nothing was read")

	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	test, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, err := (&Source{}).Discover(test, config)
	require.NoError(t, err)
	assert.Empty(t, cacheFiles(t), "a test of the connection leaves nothing")

	discovered(t, config)
	assert.Len(t, cacheFiles(t), 1)
	config["find_sources"] = false
	_, err = (&Source{}).Discover(test, config)
	require.NoError(t, err)
	assert.Len(t, cacheFiles(t), 1, "a test of the connection removes nothing")
	discovered(t, config)
	assert.Empty(t, cacheFiles(t))
}

func TestAListThatIsTooLargeIsNotRead(t *testing.T) {
	h, config := newClueHub(t)
	h.add("shop", map[string]string{"compose.yaml": "services: {db: {image: postgres}}"})
	h.padding = maxListBytes + 1
	assert.Equal(t, true, discovered(t, config)["shop"][cluesUnreadKey])
}

func TestOnlyFilesOfTheListArePicked(t *testing.T) {
	id := strings.Repeat("a", 40)
	var entries []treeEntry
	for _, p := range []string{".env", ".env.local", ".env.production", "id_rsa", "terraform.tfvars", "terraform.tfstate", "secrets.yml", "values.yaml", "package-lock.json",
		".npmrc", "docker-compose.test.yml", "tests/compose.yaml", "node_modules/a/package.json", "a/b/c/d/e/f/compose.yaml", ".envrc", "server.pem", "secrets.tf", "Credentials.tf", "db-passwords.tf", "compose.private.yml"} {
		entries = append(entries, treeEntry{Path: p, Mode: "100644", Type: "blob", SHA: id, Size: 10})
	}
	entries = append(entries, treeEntry{Path: "compose.yaml", Mode: "120000", Type: "blob", SHA: id, Size: 10},
		treeEntry{Path: "x/compose.yaml", Mode: "100644", Type: "blob", SHA: id, Size: maxClueFileBytes + 1},
		treeEntry{Path: "y/compose.yaml", Mode: "100644", Type: "blob", SHA: `"){x}`, Size: 10})
	picked, names := pickFiles(entries)
	assert.Empty(t, picked)
	assert.Empty(t, names)
	assert.Equal(t, "compose.yaml", seenIn("@acme/compose.yaml"), "a folder name with an @ is not told")
}

// TestClueCost prints what reading costs, against a server that takes as long to answer as given in MARMOT_CLUE_LATENCY.
func TestClueCost(t *testing.T) {
	latency, err := time.ParseDuration(os.Getenv("MARMOT_CLUE_LATENCY"))
	if err != nil {
		t.Skip("set MARMOT_CLUE_LATENCY, such as 200ms, to measure")
	}
	for _, n := range []int{5, 50, 500} {
		h, config := newClueHub(t)
		h.delay = latency
		for i := range n {
			files := map[string]string{}
			for j := range 12 {
				files[fmt.Sprintf("s%d/compose.yaml", j)] = fmt.Sprintf("services: {db: {image: postgres}} # %d %d", i, j)
				files[fmt.Sprintf("s%d/main.tf", j)] = fmt.Sprintf("resource \"aws_db_instance\" \"a%d_%d\" {}", i, j)
				files[fmt.Sprintf("s%d/Chart.yaml", j)] = fmt.Sprintf("name: a%d_%d", i, j)
			}
			h.add(fmt.Sprintf("r%d", i), files)
		}
		measure := func(name string, config pluginsdk.RawConfig) {
			started := time.Now()
			discovered(t, config)
			took := time.Since(started)
			trees, blobs, total := h.fileCalls()
			t.Logf("%3d repositories, %-10s %4d calls in all, %3d lists, %4d single files, %s", n, name, total, trees, blobs, took.Round(time.Millisecond))
		}
		off := pluginsdk.RawConfig{"find_sources": false}
		for k, v := range config {
			if k != "find_sources" {
				off[k] = v
			}
		}
		measure("off", off)
		measure("first run", config)
		measure("unchanged", config)
		h.noQL = true
		config["topics"] = nil
		config["token"] = testToken + "3"
		measure("REST only", config)
	}
}
