package airflow

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lake is an Airflow 2 or 3 with one DAG of two tasks and 150 datasets, which takes two pages. broken answers instead of it when it returns true.
func lake(t *testing.T, version string, broken func(w http.ResponseWriter, path string, offset int) bool) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		path := strings.TrimPrefix(r.URL.Path, "/api/"+version)
		if broken != nil && broken(w, path, offset) {
			return
		}
		say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		var sets []any
		for i := offset; i < min(offset+100, 150); i++ {
			sets = append(sets, map[string]any{"id": i, "uri": fmt.Sprintf("s3://lake/set%d", i)})
		}
		switch {
		case r.URL.Path == "/auth/token":
			w.WriteHeader(http.StatusCreated)
			say(map[string]any{"access_token": "jwt"})
		case path == "/version":
			say(map[string]any{"version": "x"})
		case path == "/dags":
			say(map[string]any{"dags": []any{map[string]any{"dag_id": "load"}}})
		case path == "/dags/load/tasks":
			say(map[string]any{"tasks": []any{map[string]any{"task_id": "a"}, map[string]any{"task_id": "b"}}})
		case path == "/dags/load/dagRuns":
			say(map[string]any{"dag_runs": []any{}})
		case path == "/datasets" && version == apiV1:
			say(map[string]any{"datasets": sets})
		case path == "/assets" && version == apiV2:
			say(map[string]any{"assets": sets})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": srv.URL, "username": "a", "password": "b"})
}

func TestTester_DatasetsThatCannotBeListed(t *testing.T) {
	for _, version := range []string{apiV1, apiV2} {
		whole, err := lake(t, version, nil)
		require.NoError(t, err)
		require.Empty(t, whole.NotRead)
		types := map[string]int{}
		for _, a := range whole.Assets {
			types[a.Type]++
		}
		require.Equal(t, 150, types["Bucket"], "%v", types)

		cut := func(w http.ResponseWriter) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		}
		for name, answer := range map[string]func(http.ResponseWriter){
			"403": func(w http.ResponseWriter) { http.Error(w, `{"detail":"no"}`, 403) },
			"404": func(w http.ResponseWriter) { http.Error(w, `{"detail":"no"}`, 404) },
			"500": func(w http.ResponseWriter) { http.Error(w, `{"detail":"no"}`, 500) },
			"cut": cut,
		} {
			for _, from := range []int{0, 100} {
				t.Run(fmt.Sprintf("%s_%s_from_%d", version, name, from), func(t *testing.T) {
					result, err := lake(t, version, func(w http.ResponseWriter, path string, offset int) bool {
						if (path == "/datasets" || path == "/assets") && offset >= from {
							answer(w)
							return true
						}
						return false
					})
					require.NoError(t, err)
					named := map[string]string{}
					for _, n := range result.NotRead {
						assert.Empty(t, n.Under)
						named[n.Type] = n.Reason
					}
					require.Contains(t, named, "Bucket", "the datasets were sent as S3 buckets")
					for _, reason := range named {
						assert.Equal(t, named["Bucket"], reason, "one warning for all of them")
					}
				})
				t.Run(fmt.Sprintf("dags_%s_%s", version, name), func(t *testing.T) {
					_, err := lake(t, version, func(w http.ResponseWriter, path string, _ int) bool {
						if path == "/dags" {
							answer(w)
							return true
						}
						return false
					})
					require.Error(t, err)
				})
			}
		}
	}
}
