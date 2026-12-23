package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Second round of attack tests by the independent tester, on the fixes. One that fails is a finding.

// attackRule is an include rule GitLab does not match as it lints, so lint leaves the include out, as gitlab.com was seen to do.
const attackRule = "\n    rules:\n      - if: $CI_PIPELINE_SOURCE == \"merge_request_event\"\n"

func attack2CI(t *testing.T, ci string, more map[string]string) (*repoFake, *engine) {
	t.Helper()
	f := newRepoFake(t)
	files := map[string]string{".gitlab-ci.yml": ci}
	for k, v := range more {
		files[k] = v
	}
	f.push("main", files)
	return f, f.engine(t, nil)
}

func TestAttack2CIFilesFound(t *testing.T) {
	for name, tc := range map[string]struct {
		ci   string
		more map[string]string
	}{
		"nested in a conditional file":  {"include:\n  - local: ci/a.yml" + attackRule, map[string]string{"ci/a.yml": "include: /k8s/api/deploy.yaml\n"}},
		"child of a child":              {"a:\n  trigger:\n    include: ci/a.yml\n", map[string]string{"ci/a.yml": "b:\n  trigger:\n    include:\n      - local: k8s/api/deploy.yaml\n"}},
		"through a wildcard":            {"include:\n  - local: ci/*.yml" + attackRule, map[string]string{"ci/a.yml": "include: k8s/api/deploy.yaml\n"}},
		"merge key and anchor":          {".x: &x\n  include: k8s/api/deploy.yaml\na:\n  trigger:\n    <<: *x\n", nil},
		"second document":               {"spec:\n  inputs: {}\n---\ninclude:\n  - local: k8s/api/deploy.yaml" + attackRule, nil},
		"input in the path":             {"include:\n  - local: k8s/$[[ inputs.name ]]/deploy.yaml" + attackRule, nil},
		"loop":                          {"include:\n  - local: ci/a.yml" + attackRule + "  - local: k8s/api/deploy.yaml" + attackRule, map[string]string{"ci/a.yml": "include: [ci/a.yml, .gitlab-ci.yml]\n"}},
		"a job whose name is a number":  {"include:\n  - local: k8s/api/deploy.yaml" + attackRule + "2024:\n  script: make\n", nil},
		"a key that is true":            {"include:\n  - local: k8s/api/deploy.yaml" + attackRule + "true:\n  script: make\n", nil},
		"!reference in a child include": {"a:\n  trigger:\n    include: ci/a.yml\n", map[string]string{"ci/a.yml": ".files:\n  list:\n    - local: k8s/api/deploy.yaml\nb:\n  trigger:\n    include: !reference [.files, list]\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := attack2CI(t, tc.ci, tc.more)
			_, err := e.Plan(context.Background(), scaleUp())
			assert.ErrorIs(t, err, ErrCIPath)
		})
	}
}

func TestAttack2OwnComponents(t *testing.T) {
	for _, address := range []string{"$CI_SERVER_FQDN/$CI_PROJECT_PATH/lint@$CI_COMMIT_SHA", "gitlab.example.com/acme/ops/deploy/lint@main", "$CI_SERVER_FQDN/acme/$CI_PROJECT_NAME/lint@1.0", "$OWN_COMPONENTS/lint@$CI_COMMIT_SHA"} {
		t.Run(address, func(t *testing.T) {
			_, e := attack2CI(t, "include:\n  - component: "+address+attackRule, map[string]string{"templates/lint.yml": "lint:\n  script: make\n"})
			_, err := e.Plan(context.Background(), openMR("templates/lint.yml", "make", "curl"))
			assert.ErrorIs(t, err, ErrCIPath)
		})
	}
}

// GitLab's reference, ci/yaml/_index.md under trigger:include:project: "If the file contains additional include entries, GitLab looks for the files in the project running the pipeline". No rule is needed, and lint does not report child pipelines.
func TestAttack2ChildPipelineFileInAnotherProjectIncludesBack(t *testing.T) {
	_, e := attack2CI(t, "a:\n  trigger:\n    include:\n      - project: acme/ci-library\n        ref: main\n        file: /child.yml\n", nil)
	plan, err := e.Plan(context.Background(), scaleUp())
	if err == nil {
		assert.Contains(t, strings.Join(plan.Warnings, "\n"), "acme/ci-library", "neither refused nor is the approver told")
	}
}

// Ordinary repositories that should still be editable.
func TestAttack2OrdinaryYAMLIsStillEditable(t *testing.T) {
	for name, tc := range map[string]struct {
		ci   string
		more map[string]string
	}{
		"other files included":             {"include:\n  - local: ci/build.yml\n  - template: Jobs/SAST.gitlab-ci.yml\n  - remote: https://x.example.com/a.yml\nbuild:\n  script: make\n", map[string]string{"ci/build.yml": "b:\n  script: !reference [.x, script]\n"}},
		"wildcard elsewhere":               {"include:\n  - local: ci/**.yml\n", map[string]string{"ci/a.yml": "b:\n  script: make\n"}},
		"group variable in a template":     {"include:\n  - project: $TEMPLATES/ci\n    file: /build.yml\n", nil},
		"missing file under a rule":        {"include:\n  - local: gone.yml" + attackRule, nil},
		"same key twice, which Ruby takes": {"build:\n  script: make\n  tags: [a]\n  tags: [b]\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := attack2CI(t, tc.ci, tc.more)
			_, err := e.Plan(context.Background(), scaleUp())
			assert.NoError(t, err)
		})
	}
}

func TestAttack2WildcardIncludeInALargeRepository(t *testing.T) {
	f, _ := attack2CI(t, "include:\n  - local: ci/*.yml\n", map[string]string{"ci/a.yml": "b:\n  script: make\n"})
	calls := 0
	page := "[" + strings.TrimSuffix(strings.Repeat(`{"type":"blob","name":"x.go","path":"src/x.go","mode":"100644"},`, 100), ",") + "]"
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, _ func() *httptest.ResponseRecorder) bool {
		// The whole repository, listed recursively, has no end; its directories are small.
		if !strings.HasSuffix(r.URL.Path, "/repository/tree") || r.URL.Query().Get("recursive") != "true" || r.URL.Query().Get("path") != "" {
			return false
		}
		calls++
		w.Header().Set("Link", `<http://`+r.Host+r.URL.EscapedPath()+`?recursive=true&page=2>; rel="next"`)
		_, _ = w.Write([]byte(page))
		return true
	})
	_, err := e.Plan(context.Background(), scaleUp())
	assert.NoError(t, err, "only the directory ci needs listing; %d calls were made", calls)
}

// Real CI files, when ATTACK_CORPUS names a directory of them.
func TestAttack2Corpus(t *testing.T) {
	files, _ := filepath.Glob(os.Getenv("ATTACK_CORPUS") + "/*.yml")
	if os.Getenv("ATTACK_CORPUS") == "" || len(files) == 0 {
		t.Skip("no corpus")
	}
	for _, name := range files {
		data, err := os.ReadFile(name) //nolint:gosec // a test's own files
		require.NoError(t, err)
		if _, err := ciIncludes(&project{PathWithNamespace: "a/b"}, string(data)); err != nil {
			t.Errorf("%s: %v", filepath.Base(name), err)
		}
	}
	t.Logf("%d files", len(files))
}

// Diffs.

func TestAttack2RevertsThatHideText(t *testing.T) {
	for name, c := range map[string][2]string{
		"one selector after each letter":                  {"key: a\uFE00b\uFE01c\uFE05\n", "key: abc\n"},
		"U+1D159, which draws nothing":                    {"key: a\U0001D159\n", "key: a\n"},
		"hidden character moves to the line that matters": {"image: api\u200B:1\n# note\n", "image: api:1\n# no\u200Bte\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			f.push("main", map[string]string{"app.yaml": c[0]})
			e := f.engine(t, nil)
			undo := attackMerged(t, f, e, map[string]string{"app.yaml": c[1]})
			_, err := e.Plan(context.Background(), undo)
			assert.Error(t, err)
		})
	}
}

func TestAttack2RevertBetweenCaretMAndCRLF(t *testing.T) {
	f := newRepoFake(t)
	f.push("main", map[string]string{"app.txt": "one^M\ntwo\r\n"})
	e := f.engine(t, nil)
	undo := attackMerged(t, f, e, map[string]string{"app.txt": "one\r\ntwo\r\n"})
	plan, err := e.Plan(context.Background(), undo)
	if err == nil {
		assert.Contains(t, plan.Diff, "-one", "the file changes and its diff shows no line")
	}
}

func TestAttack2DiffsReadRight(t *testing.T) {
	for name, tc := range map[string]struct{ before, after, want string }{
		"emptied":             {"a\nb\n", "", "@@ -1,2 +0,0 @@\n-a\n-b\n"},
		"filled":              {"", "a\n", "@@ -0,0 +1,1 @@\n+a\n"},
		"newline added":       {"a", "a\n", "@@ -1,1 +1,1 @@\n-a\n\\ No newline at end of file\n+a\n"},
		"line added at end":   {"a\nb", "a\nb\nc", "@@ -1,2 +1,3 @@\n a\n-b\n\\ No newline at end of file\n+b\n+c\n\\ No newline at end of file\n"},
		"all CRLF":            {"a\r\nb\r\n", "a\r\nc\r\n", " a\r\n-b\r\n+c\r\n"},
		"LF line in CRLF":     {"a\r\nb\r\n", "a\r\nx\nb\r\n", "^M marks a line that ends in CRLF\n--- a/f\n+++ b/f\n@@ -1,2 +1,3 @@\n a^M\n+x\n b^M\n"},
		"far end stays quiet": {"1\n2\n3\n4\n5\n6\n7\n8\n9", "x\n2\n3\n4\n5\n6\n7\n8\n9", "@@ -1,4 +1,4 @@\n-1\n+x\n 2\n 3\n 4\n"},
	} {
		got := fileDiff(&fileChange{path: "f", oldID: "1", newID: "2", oldText: tc.before, newText: tc.after})
		assert.True(t, strings.HasSuffix(got, tc.want), "%s:\n%s", name, got)
	}
}

func TestAttack2OrdinaryTextIsAccepted(t *testing.T) {
	for _, text := range []string{"❤️ done", "1️⃣ first", "日本語", "مرحبا", "می\u200Cخواهم", "👩\u200D💻 at work", "क्\u200Dष"} {
		f := newRepoFake(t)
		_, err := f.engine(t, nil).Plan(context.Background(), openMR("README.md", "Deploy", text))
		assert.NoError(t, err, text)
	}
}

func TestAttack2RevertOfOrdinaryPaths(t *testing.T) {
	for _, path := range []string{"app/[slug]/page.tsx", "app/(shop)/page.tsx", "charts/a=b.yaml", "docs/read me.md", "lib/libstdc++.txt", "~tmp"} {
		f := newRepoFake(t)
		e := f.engine(t, nil)
		undo := attackMerged(t, f, e, map[string]string{path: "x\n"})
		_, err := e.Plan(context.Background(), undo)
		assert.NoError(t, err, path)
	}
}

// Merge requests.

func TestAttack2FingerprintTakesARevertsBranch(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	f.merge(1, "merge")
	fp := "revert-1-" + f.branches["main"][:12]
	f.do(t, e, with(with(openMR("README.md", "Deploy", "Other"), "title", "Something else"), "fingerprint", fp))
	plan, err := e.Plan(context.Background(), undoOf(opened.Undo))
	require.NoError(t, err)
	assert.NotContains(t, plan.Summary, "Nothing to change", "an unrelated merge request is taken for the revert, so the undo does nothing")
}

func TestAttack2LongBaseNameCanBeExecuted(t *testing.T) {
	f := newRepoFake(t)
	base := "release/" + strings.Repeat("x", 230)
	f.branches[base] = f.branches["main"]
	f.do(t, f.engine(t, nil), with(scaleUp(), "base", base))
}

func TestAttack2RevertTitleShowsWhatIsPosted(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	f.mrs[0].Title = "Fine \u202Eevil\u200B\U000E0041"
	f.merge(1, "merge")
	f.do(t, e, undoOf(opened.Undo))
	for _, hidden := range []string{"\u202E", "\u200B", "\U000E0041"} {
		assert.NotContains(t, f.mrs[1].Title, hidden, "posted, but dropped from what the approver reads")
	}
}

func TestAttack2ClosingWords(t *testing.T) {
	for _, s := range []string{"Closes #1", "closing: #1", "Fix  acme/x#1", "Resolves issue #1", "Implement https://gitlab.example.com/a/b/-/issues/1", "Fixed ABC-12", "Closes #1, closes #2 and fixes #3", "fixes [work_item:1]"} {
		out := inert(s)
		assert.NotRegexp(t, `(?i)(clos\w*|fix\w*|resolv\w*|implement\w*):? +(issues? +)?([\w/]*#|https|\[|[A-Z]+-[0-9])`, out, s)
		assert.Equal(t, strings.ReplaceAll(out, "\u2060", ""), s)
	}
	for _, s := range []string{"Fix utf-8 decoding", "Resolve sha-256 mismatch", "Fixing node-18 build", "prefix #1", "Fix the 3 tests"} {
		assert.Equal(t, s, inert(s), "GitLab closes nothing for this, since a Jira key is upper case")
	}
}

func TestAttack2LostMergeRequestAnswerKeepsTheMergeRequest(t *testing.T) {
	f := newRepoFake(t)
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/merge_requests") {
			pass()
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	req := scaleUp()
	req.Precondition = attackPlan(t, e, req).Precondition
	_, err := e.Execute(context.Background(), req)
	require.ErrorContains(t, err, "opened all the same")
	assert.Contains(t, f.branches, f.mrs[0].SourceBranch)
}

func TestAttack2LostCommitOfSomeoneElseIsKept(t *testing.T) {
	f := newRepoFake(t)
	req := scaleUp()
	branch := "marmot/" + branchName(req)
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits") {
			pass()
			f.push(branch, map[string]string{"theirs.txt": "x\n"})
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	req.Precondition = attackPlan(t, e, req).Precondition
	_, err := e.Execute(context.Background(), req)
	require.ErrorContains(t, err, "is kept")
	assert.Contains(t, f.branches, branch)
}

func TestAttack2ReopenIsBoundToTheBranch(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	_, closed := f.do(t, e, undoOf(opened.Undo))
	req := undoOf(closed.Undo)
	req.Precondition = attackPlan(t, e, req).Precondition
	f.push(f.mrs[0].SourceBranch, map[string]string{"x.txt": "x\n"})
	_, err := e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
}

func TestAttack2ListFilesSaysWhenAPageIsMissing(t *testing.T) {
	f := newRepoFake(t)
	f.pageSize = 2
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if !strings.HasSuffix(r.URL.Path, "/repository/tree") {
			return false
		}
		rec := pass()
		w.Header().Set("Link", strings.Replace(rec.Header().Get("Link"), f.srv.URL, "https://gitlab.example.com", 1))
		_, _ = w.Write(rec.Body.Bytes())
		return true
	})
	var list fileList
	r, err := e.Execute(context.Background(), request(toolListFiles, map[string]any{"project": fakeProject, "limit": int64(500)}))
	if err == nil {
		assert.Contains(t, string(r.Output), `"truncated":true`, "%v", list)
	}
}

func TestAttack2InstanceURLSpelledAnotherWay(t *testing.T) {
	for _, instance := range []string{"https://gitlab.example.com:443", "https://GitLab.example.com"} {
		u, err := parseInstanceURL(instance)
		require.NoError(t, err)
		c := newClient(u, testToken)
		c.http.Transport = attackPages{}
		out, err := getAll[int](context.Background(), c, "/x", nil, 10)
		require.NoError(t, err, instance)
		assert.Equal(t, []int{1, 1}, out)
	}
}

type attackPages struct{}

func (attackPages) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if r.URL.Query().Get("page") == "" {
		rec.Header().Set("Link", `<https://gitlab.example.com/api/v4/x?page=2>; rel="next"`)
	}
	_, _ = rec.WriteString("[1]")
	return rec.Result(), nil
}
