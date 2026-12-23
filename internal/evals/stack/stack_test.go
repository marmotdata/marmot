//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

func TestTheServerIsToldWhereTheKeyIsAndNotTheKey(t *testing.T) {
	env := func(vars map[string]string) []string { return modelEnv(func(name string) string { return vars[name] }) }

	assert.Empty(t, env(map[string]string{"MARMOT_EVAL_API_KEY": "the-key"}))
	assert.Equal(t, []string{"MARMOT_MODELS_NAME=eval", "MARMOT_MODELS_PROTOCOL=openai", "MARMOT_MODELS_MODEL=gpt-oss-32k", "MARMOT_MODELS_CONTEXT_TOKENS=32768", "MARMOT_MODELS_DEFAULTS_CHAT=eval", "MARMOT_MODELS_DEFAULTS_AGENTS=eval", "MARMOT_MODELS_BASE_URL=http://127.0.0.1:11434/v1"},
		env(map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss-32k"}))

	claude := env(map[string]string{"MARMOT_EVAL_MODEL": "claude-haiku-5-5", "MARMOT_EVAL_API_KEY": "the-key"})
	assert.Contains(t, claude, "MARMOT_MODELS_PROTOCOL=anthropic")
	assert.Contains(t, claude, "MARMOT_MODELS_API_KEY_ENV=MARMOT_EVAL_API_KEY")
	assert.NotContains(t, strings.Join(claude, " "), "the-key")
	assert.NotContains(t, strings.Join(claude, " "), "BASE_URL")
}

func TestOnlyItsOwnServerIsStopped(t *testing.T) {
	other := exec.Command("sleep", "30")
	require.NoError(t, other.Start())
	exited := make(chan struct{})
	go func() { _ = other.Wait(); close(exited) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-exited })

	require.NoError(t, (&stack{PID: other.Process.Pid, Binary: filepath.Join(t.TempDir(), "marmot")}).stop())
	select {
	case <-exited:
		t.Fatal("a process that is not the stack's own was stopped")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, (&stack{PID: other.Process.Pid, Binary: "sleep"}).stop())
	<-exited
}

func TestDownWithoutAStack(t *testing.T) {
	require.NoError(t, down(t.TempDir()))
}

func TestDownKeepsWhatExplainsTheResults(t *testing.T) {
	out := t.TempDir()
	for _, name := range []string{"stack.env", "marmot", "marmot.log"} {
		require.NoError(t, os.WriteFile(filepath.Join(out, name), []byte("x"), 0o600))
	}
	require.NoError(t, write(filepath.Join(out, "stack.json"), stack{Binary: filepath.Join(out, "marmot")}))
	require.NoError(t, down(out))
	left, err := os.ReadDir(out)
	require.NoError(t, err)
	require.Len(t, left, 1)
	assert.Equal(t, "marmot.log", left[0].Name())
}

func TestTheRepositorysSeedsAreFound(t *testing.T) {
	root, err := repository(t.Context())
	require.NoError(t, err)
	found, err := open(root, nil)
	require.NoError(t, err)
	var names []string
	for _, s := range found {
		names = append(names, s.Name)
	}
	assert.Equal(t, []string{"boathire", "laundry"}, names)

	twice := filepath.Join(root, "internal", "evals", "seeds", "laundry")
	_, err = open(root, []string{twice, twice})
	assert.ErrorContains(t, err, "same name or source")
}

// TestCatalogueAddsWhatTheFileHolds runs a catalog.yaml against a server that only writes down what it is asked.
func TestCatalogueAddsWhatTheFileHolds(t *testing.T) {
	seed, err := seeds.Open("../seeds/testdata/kiosk")
	require.NoError(t, err)
	catalog, err := seed.Catalog(nil)
	require.NoError(t, err)

	asked := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		asked[r.Method+" "+r.URL.Path] = append(asked[r.Method+" "+r.URL.Path], string(body))
		reply := `{"id": "id-` + strings.Trim(strings.ReplaceAll(r.URL.Path, "/", "-"), "-") + `", "mrn": "mrn://made"}`
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/ingestion/runs/"):
			reply = `{"status": "succeeded"}`
		case r.URL.Path == "/api/v1/knowledge/kinds":
			reply = `{"kinds": [{"id": "runbook", "type": "Runbook", "default_status": "active"}]}`
		case r.URL.Path == "/api/v1/assets/search":
			q := r.URL.Query().Get("q")
			reply = `{"assets": [{"id": "wrong", "type": "Table", "mrn": "mrn://asset/table/postgresql/other.public.` + q + `"}, {"id": "` + q + `", "type": "Table", "mrn": "mrn://asset/table/postgresql/kiosk.public.` + q + `"}]}`
		}
		_, _ = w.Write([]byte(reply)) //nolint:gosec // G705: a fake that answers in JSON
	}))
	defer server.Close()

	pipeline, err := (&client{base: server.URL}).catalogue(t.Context(), catalog, "postgres://reader:pw@127.0.0.1:5555/kiosk?sslmode=disable")
	require.NoError(t, err)
	assert.Equal(t, "id-api-v1-ingestion-schedules", pipeline)
	require.Len(t, asked["POST /api/v1/ingestion/schedules"], 1)
	assert.Contains(t, asked["POST /api/v1/ingestion/schedules"][0], `"queryable":true`)
	for call, says := range map[string]string{
		"PUT /api/v1/assets/sales":                       `{"user_description": "Every sale at the stands. A stand that closed keeps its sales."}`,
		"POST /api/v1/assets/tags/sales":                 `{"tag": "money"}`,
		"POST /api/v1/assets/terms/sales":                `{"term_ids": ["id-api-v1-glossary"]}`,
		"PUT /api/v1/assets/field-annotations/sales":     `{"schema": "columns", "path": "given_back", "glossary_term_ids": ["id-api-v1-glossary"]}`,
		"POST /api/v1/lineage/direct":                    `{"source": "mrn://asset/table/postgresql/kiosk.public.sales", "target": "mrn://made", "type": "DIRECT"}`,
		"PUT /api/v1/knowledge/entries/id-api-v1-assets": `{"status": "active", "fields": null, "links": [{"relation": "applies_to", "target_id": "sales"}]}`,
	} {
		if assert.Len(t, asked[call], 1, call) {
			assert.JSONEq(t, says, asked[call][0], call)
		}
	}
	assert.Len(t, asked["POST /api/v1/assets/owners/"], 2)
	assert.Len(t, asked["POST /api/v1/docs/entity/asset/pages"], 1)
}
