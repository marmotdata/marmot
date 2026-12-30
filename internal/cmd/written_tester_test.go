package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// Written by a tester who did not write the change. Ending a zone is a run that found nothing, so the server's one warning about what was kept comes back here and nowhere else.
func TestTester_EndingAZoneSaysWhatWasKept(t *testing.T) {
	const kept = "Assets no source describes any more, kept because people wrote on them: 1 (mrn://asset/table/postgresql@home/old)."
	var completed []CompleteRunRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case apiRunsStart:
			_ = json.NewEncoder(w).Encode(plugin.Run{RunID: "run-1"})
		case apiRunsComplete:
			var req CompleteRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			completed = append(completed, req)
			_, _ = w.Write([]byte(`{}`))
		default:
			_ = json.NewEncoder(w).Encode(BatchCreateResponse{Warnings: []string{kept}})
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "token", true)
	require.NoError(t, err)

	stdin, stdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	in, yes, err := os.Pipe()
	require.NoError(t, err)
	_, _ = yes.WriteString("y\n")
	_ = yes.Close()
	out, printed, err := os.Pipe()
	require.NoError(t, err)
	os.Stdin, os.Stdout = in, printed
	err = runDestroyZone(context.Background(), plugin.Config{Name: "lab", Runs: []plugin.SourceRun{{"postgresql": plugin.RawPluginConfig{}}}}, client, "home")
	_ = printed.Close()
	os.Stdin, os.Stdout = stdin, stdout
	require.NoError(t, err)
	said, _ := io.ReadAll(out)

	require.Len(t, completed, 1)
	t.Logf("printed:\n%s", said)
	assert.Contains(t, string(said), "kept because people wrote on them")
	require.NotNil(t, completed[0].Summary)
	assert.NotEmpty(t, completed[0].Summary.Warnings, "the run's page has it neither")
}
