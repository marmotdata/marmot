package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// between puts a server in front of f whose answer, when it gives one, is
// GitHub's.
func between(t *testing.T, f *fakeGitHub, answer func(w http.ResponseWriter, req *http.Request) bool) pluginsdk.RawConfig {
	t.Helper()
	config := f.config(nil)
	at, err := url.Parse(config["base_url"].(string))
	require.NoError(t, err)
	through := httputil.NewSingleHostReverseProxy(at)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !answer(w, req) {
			through.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	config["base_url"] = srv.URL
	return config
}

func TestAReadThatGitHubDoesNotAnswerSaysWhenToAskAgain(t *testing.T) {
	limited := func(wait string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			if wait != "" {
				w.Header().Set("Retry-After", wait)
			}
			fail(w, http.StatusForbidden, "You have exceeded a secondary rate limit")
		}
	}
	for name, tc := range map[string]struct {
		answer func(w http.ResponseWriter)
		code   codes.Code
		said   string
	}{
		"a limit of a minute":   {limited("60"), codes.ResourceExhausted, "GitHub takes no more requests for now. Try again in a minute."},
		"one of ten":            {limited("600"), codes.ResourceExhausted, "GitHub takes no more requests for now. Try again in 10 minutes."},
		"one that says no time": {limited(""), codes.ResourceExhausted, "GitHub takes no more requests for now. Try again in a few minutes."},
		"down":                  {func(w http.ResponseWriter) { fail(w, http.StatusBadGateway, "Bad Gateway") }, codes.Unavailable, "GitHub did not answer. Try again in a moment."},
		"cut off":               {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, codes.Unavailable, "GitHub did not answer. Try again in a moment."},
	} {
		t.Run(name, func(t *testing.T) {
			f := readFixture(t)
			config := between(t, f, func(w http.ResponseWriter, _ *http.Request) bool { tc.answer(w); return true })
			began := time.Now()
			_, err := new(Source).ExecuteTool(context.Background(), config, request(toolReadFile, map[string]any{"repo": "pipelines", "path": "README.md"}))
			require.Error(t, err)
			assert.Equal(t, tc.code, status.Code(err))
			assert.Equal(t, tc.said, status.Convert(err).Message())
			assert.Less(t, time.Since(began), 10*time.Second, "nobody waits a limit out")
		})
	}
}

func TestAPullRequestIsReadWithoutTheChecksItMayNotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse []string
		state  string
		checks int
		said   string
	}{
		"both":     {[]string{"/check-runs", "/status"}, "unknown", 0, "checks are left out: the token may not read them; commit statuses are left out: the token may not read them"},
		"checks":   {[]string{"/check-runs"}, "unknown", 1, "checks are left out: the token may not read them"},
		"statuses": {[]string{"/status"}, "unknown", 1, "commit statuses are left out: the token may not read them"},
		"none":     {nil, "success", 2, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := toolFixture(t)
			number := openOne(t, f, writeEngine(t, f, nil))
			head := f.push("pipelines", branchOf(f, 1), map[string]string{"a.txt": "b\n"})
			f.addCheck(head, "test", "completed", "success")
			f.statuses[head] = []map[string]any{{"context": "lint", "state": "success"}}
			config := between(t, f, func(w http.ResponseWriter, req *http.Request) bool {
				for _, end := range tc.refuse {
					if strings.HasSuffix(req.URL.Path, end) {
						fail(w, http.StatusForbidden, "Resource not accessible by integration")
						return true
					}
				}
				return false
			})
			e, err := newEngine(config, "chat_turn:1")
			require.NoError(t, err)
			_, out := runRead[pullRequestDetail](t, e, request(toolReadPullRequest, map[string]any{"repo": "pipelines", "number": number}))
			assert.Equal(t, tc.state, out.Checks.State)
			assert.Len(t, out.Checks.Checks, tc.checks)
			assert.Equal(t, tc.said, out.ChecksError)
		})
	}
}
