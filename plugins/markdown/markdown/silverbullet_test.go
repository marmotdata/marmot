package markdown

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testToken = "test-token"

// fakeSilverBullet serves a space the way SilverBullet 3's /.fs API does:
// a JSON listing, files with a sha256 ETag, conditional PUTs, hidden paths
// refused and browser-style requests redirected to the UI.
type fakeSilverBullet struct {
	mu    sync.Mutex
	files map[string]string
	puts  []http.Header
	srv   *httptest.Server
}

func newFakeSilverBullet(t *testing.T, files map[string]string) *fakeSilverBullet {
	t.Helper()
	f := &fakeSilverBullet{files: files}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSilverBullet) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Redirect(w, r, "/.auth", http.StatusFound)
		return
	}
	if r.Header.Get("X-Sync-Mode") != "true" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/.fs" || r.URL.Path == "/.fs/" {
		type meta struct {
			Name         string `json:"name"`
			LastModified int64  `json:"lastModified"`
			Created      int64  `json:"created"`
			ContentType  string `json:"contentType"`
			Size         int    `json:"size"`
			Perm         string `json:"perm"`
		}
		var out []meta
		for name, content := range f.files {
			out = append(out, meta{Name: name, LastModified: 1, Created: 1, ContentType: "text/markdown", Size: len(content), Perm: "rw"})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	name, err := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/.fs/"))
	if err != nil || !strings.HasPrefix(r.URL.Path, "/.fs/") {
		http.NotFound(w, r)
		return
	}
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			http.NotFound(w, r)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		content, ok := f.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "application/octet-stream") {
			w.Header().Set("ETag", `"`+revisionOf([]byte(content))+`"`)
		}
		_, _ = io.WriteString(w, content)
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		current, ok := f.files[name]
		if m := r.Header.Get("If-Match"); m != "" && (!ok || strings.Trim(m, `"`) != revisionOf([]byte(current))) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		f.files[name] = string(body)
		f.puts = append(f.puts, r.Header.Clone())
		w.Header().Set("ETag", `"`+revisionOf(body)+`"`)
		_, _ = io.WriteString(w, "OK")
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeSilverBullet) file(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[name]
}

func (f *fakeSilverBullet) set(name, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = content
}

const kafkaRunbook = `---
kind: runbook
owners: [team:Data Platform]
applies_to: [mrn://asset/topic/kafka/orders]
status: draft
---
# Restart the Kafka consumers

Use this when lag keeps growing.

1. Scale down.
2. Scale up.
`

func spaceFiles() map[string]string {
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	return map[string]string{
		"Knowledge/Runbooks/Restart Kafka.md": kafkaRunbook,
		"Knowledge/Facts/Staging.md":          "---\nkind: fact\nquestion: When is staging reset?\n---\n# Staging resets\n\nEvery Sunday at 02:00 with key " + key + ".\n",
		"Knowledge/Library/Std/Thing.md":      "---\nkind: guide\n---\n# Library page\n",
		"Knowledge/.env":                      "TOKEN=x",
		"Journal/2026-12-01.md":               "---\nkind: fact\n---\n# Outside the folder\n",
		"Knowledge/diagram.png":               "PNG",
	}
}

func sbConfig(f *fakeSilverBullet) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"silverbullet": map[string]any{"url": f.srv.URL, "token": testToken, "folder": "Knowledge"},
		"exclude":      []any{"Library/**"},
		"tools":        map[string]any{"paths": []any{"Runbooks/**"}},
	}
}

func TestSilverBulletDiscover(t *testing.T) {
	f := newFakeSilverBullet(t, spaceFiles())
	result := discover(t, sbConfig(f))
	assets := byPath(result)
	assert.ElementsMatch(t, []string{"Runbooks/Restart Kafka.md", "Facts/Staging.md"}, keys(assets))

	a := assets["Runbooks/Restart Kafka.md"]
	assert.Equal(t, "Runbook", a.Type)
	assert.Equal(t, []string{"SilverBullet"}, a.Providers)
	assert.Equal(t, `mrn://asset/runbook/silverbullet/"127.0.0.1".runbooks.restart-kafka`, *a.MRN)
	assert.Equal(t, f.srv.URL+"/Knowledge/Runbooks/Restart%20Kafka", a.Metadata["source_url"])
	assert.Equal(t, "silverbullet", a.Metadata["source_backend"])
	assert.Equal(t, revisionOf([]byte(kafkaRunbook)), a.Metadata["source_revision"])
	assert.Equal(t, "draft", knowledgeOf(a)["status"])

	fact := assets["Facts/Staging.md"]
	assert.Contains(t, *fact.Description, "with key REDACTED.")
}

func TestSilverBulletAuthAndRedirects(t *testing.T) {
	f := newFakeSilverBullet(t, spaceFiles())
	config := sbConfig(f)
	config["silverbullet"].(map[string]any)["token"] = "wrong"
	_, err := (&Source{}).Discover(context.Background(), config)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirected", "a redirect is reported, never followed with the token")
}

func TestSilverBulletTokenFromEnvironment(t *testing.T) {
	f := newFakeSilverBullet(t, spaceFiles())
	t.Setenv(tokenEnv, testToken)
	config := sbConfig(f)
	delete(config["silverbullet"].(map[string]any), "token")
	result := discover(t, config)
	assert.Len(t, result.Assets, 2)
}

var testStamps = pluginsdk.ToolRequest{Identity: "user:alice@example.com", Origin: "task_run:3f1c"}

func toolRequest(tool string, params map[string]any) pluginsdk.ToolRequest {
	req := testStamps
	req.Tool, req.Params = tool, params
	return req
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func TestReadEntrySource(t *testing.T) {
	f := newFakeSilverBullet(t, spaceFiles())
	s := &Source{}
	ctx := context.Background()

	res, err := s.ExecuteTool(ctx, sbConfig(f), toolRequest(toolReadEntrySource, map[string]any{"path": "Facts/Staging.md"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out sourceRead
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Contains(t, out.Content, "with key REDACTED.")
	assert.Equal(t, 1, out.Redactions)
	assert.Equal(t, revisionOf([]byte(f.file("Knowledge/Facts/Staging.md"))), out.Revision, "the revision of the raw file, for propose_edit")
	assert.False(t, out.Editable, "Facts are outside tools.paths")

	res, err = s.ExecuteTool(ctx, sbConfig(f), toolRequest(toolReadEntrySource, map[string]any{"path": "Runbooks/Restart Kafka.md"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.True(t, out.Editable)
	assert.Equal(t, kafkaRunbook, out.Content)

	for path, code := range map[string]codes.Code{
		"Library/Std/Thing.md": codes.PermissionDenied, // excluded
		"diagram.png":          codes.PermissionDenied, // not included
		"Runbooks/Missing.md":  codes.NotFound,
		"../Journal/x.md":      codes.InvalidArgument,
	} {
		_, err := s.ExecuteTool(ctx, sbConfig(f), toolRequest(toolReadEntrySource, map[string]any{"path": path}))
		assert.Equal(t, code, status.Code(err), "%s: %v", path, err)
	}
	_, err = s.ExecuteTool(ctx, sbConfig(f), toolRequest(toolReadEntrySource, map[string]any{"path": ".env"}))
	assert.Error(t, err, "a hidden or credentials file is never read")
}

func TestProposeEditAndUndo(t *testing.T) {
	f := newFakeSilverBullet(t, spaceFiles())
	s := &Source{}
	ctx := context.Background()
	const p = "Runbooks/Restart Kafka.md"
	original := f.file("Knowledge/" + p)

	req := toolRequest(toolProposeEdit, map[string]any{
		"path":          p,
		"base_revision": revisionOf([]byte(original)),
		"old_1":         "status: draft",
		"new_1":         "status: active",
		"old_2":         "2. Scale up.\n",
		"new_2":         "2. Scale up.\n3. Check lag falls within five minutes.\n",
	})
	plan, err := s.PlanTool(ctx, sbConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, revisionOf([]byte(original)), plan.Precondition)
	assert.Contains(t, plan.Diff, "-status: draft\n+status: active\n")
	assert.Contains(t, plan.Diff, "+3. Check lag falls within five minutes.\n")
	assert.Equal(t, original, f.file("Knowledge/"+p), "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, sbConfig(f), req)
	require.NoError(t, err)
	edited := f.file("Knowledge/" + p)
	assert.Contains(t, edited, "status: active")
	assert.Contains(t, edited, "3. Check lag")
	require.Len(t, f.puts, 1)
	assert.Equal(t, `"`+revisionOf([]byte(original))+`"`, f.puts[0].Get("If-Match"), "the write is conditional on the planned revision")
	assert.Equal(t, "external", f.puts[0].Get("X-Source"))
	assert.Equal(t, "task_run:3f1c", f.puts[0].Get("X-Client-Id"))

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolProposeEdit, res.Undo.Tool)
	undo := testStamps
	undo.Tool, undo.Params = res.Undo.Tool, res.Undo.Params
	undoPlan, err := s.PlanTool(ctx, sbConfig(f), undo)
	require.NoError(t, err)
	undo.Precondition = undoPlan.Precondition
	_, err = s.ExecuteTool(ctx, sbConfig(f), undo)
	require.NoError(t, err)
	assert.Equal(t, original, f.file("Knowledge/"+p), "undo restores the previous content byte for byte")
}

func TestProposeEditRefusals(t *testing.T) {
	ctx := context.Background()
	s := &Source{}
	const p = "Runbooks/Restart Kafka.md"

	t.Run("changed after the plan", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": p, "old_1": "status: draft", "new_1": "status: active"})
		plan, err := s.PlanTool(ctx, sbConfig(f), req)
		require.NoError(t, err)
		f.set("Knowledge/"+p, strings.Replace(kafkaRunbook, "Scale down.", "Scale down slowly.", 1))
		req.Precondition = plan.Precondition
		_, err = s.ExecuteTool(ctx, sbConfig(f), req)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
		assert.Empty(t, f.puts)
	})
	t.Run("changed since it was read", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": p, "base_revision": "sha256:" + strings.Repeat("0", 64), "old_1": "status: draft", "new_1": "status: active"})
		_, err := s.PlanTool(ctx, sbConfig(f), req)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	})
	t.Run("changed between the last read and the write", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		sb, err := newSilverBullet(&SilverBulletConfig{URL: f.srv.URL, Token: testToken, Folder: "Knowledge"})
		require.NoError(t, err)
		err = sb.write(ctx, p, []byte("new"), revisionOf([]byte("something else")), "task_run:1")
		assert.ErrorIs(t, err, errStale, "SilverBullet's If-Match check")
		assert.Equal(t, kafkaRunbook, f.file("Knowledge/"+p))
	})
	t.Run("outside tools.paths", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": "Facts/Staging.md", "old_1": "Sunday", "new_1": "Saturday"})
		_, err := s.PlanTool(ctx, sbConfig(f), req)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
	})
	t.Run("adding a credential", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": p, "old_1": "1. Scale down.", "new_1": "1. Log in with token ghp_" + strings.Repeat("Ab3", 12)})
		_, err := s.PlanTool(ctx, sbConfig(f), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "credential")
	})
	t.Run("a passage that is not there", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": p, "old_1": "Scale sideways.", "new_1": "x"})
		_, err := s.PlanTool(ctx, sbConfig(f), req)
		assert.ErrorContains(t, err, "does not occur")
	})
	t.Run("execute needs the plan's precondition", func(t *testing.T) {
		f := newFakeSilverBullet(t, spaceFiles())
		req := toolRequest(toolProposeEdit, map[string]any{"path": p, "old_1": "status: draft", "new_1": "status: active"})
		_, err := s.ExecuteTool(ctx, sbConfig(f), req)
		assert.Error(t, err)
		assert.Empty(t, f.puts)
	})
	t.Run("a folder read from Git or disk is never written", func(t *testing.T) {
		root := copyHandbook(t)
		config := pluginsdk.RawConfig{"path": root, "tools": map[string]any{"paths": []any{"**"}}}
		req := toolRequest(toolProposeEdit, map[string]any{"path": "runbooks/restart-kafka.md", "old_1": "Scale", "new_1": "Size"})
		_, err := s.PlanTool(ctx, config, req)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, err.Error(), "open_pull_request")
	})
}

func TestSilverBulletURLs(t *testing.T) {
	sb, err := newSilverBullet(&SilverBulletConfig{URL: "https://notes.example.com/", Folder: "/Knowledge/"})
	require.NoError(t, err)
	assert.Equal(t, "https://notes.example.com/.fs/Knowledge/On%20call/Kafka%20lag%3F.md", sb.fsURL(sb.spacePath("On call/Kafka lag?.md")))
	assert.Equal(t, "https://notes.example.com/Knowledge/On%20call/Kafka", sb.link("On call/Kafka.md"))
}
