//go:build !windows

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	ossignal "os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func startIngest(t *testing.T, url, settings string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "pipeline.yaml")
	require.NoError(t, os.WriteFile(file, []byte(fmt.Sprintf("name: nightly\nruns:\n  - %s: %s\n", countedPlugin, settings)), 0o600))
	// The plugin itself is in the binary; a file of its name keeps the CLI from downloading one.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "marmot-plugin-"+countedPlugin), []byte("#!/bin/sh\nexit 1\n"), 0o700)) //nolint:gosec // G306: it has to be executable
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), os.Args[0], "ingest", "-c", file, "--host", url)            //nolint:gosec // G204: this test binary
	said := &bytes.Buffer{}
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, said, said
	cmd.Env = append(os.Environ(), asMarmot+"=1", "HOME="+dir, "XDG_CONFIG_HOME="+dir, "MARMOT_API_KEY=", "MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_DIR="+dir)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, said
}

func TestAnIngestThatIsStoppedOrKilledIsEndedAndTheNextPutsItRight(t *testing.T) {
	db := pgtest.TempDB(t)
	p := pipelines{t, db, runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))}
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ROLE", "admin")
	t.Setenv("MARMOT_PIPELINES_CLAIM_EXPIRY", "1")
	server := startMarmot(t, db)
	last := func() (id string) {
		_ = db.QueryRow(t.Context(), `SELECT id::text FROM ingestion_job_runs WHERE claimed_by = 'marmot ingest' ORDER BY created_at DESC LIMIT 1`).Scan(&id)
		return id
	}

	// A CI that stops it, a person who presses Ctrl-C and one who closes the terminal.
	before := ""
	for signal, code := range map[os.Signal]int{syscall.SIGTERM: 143, os.Interrupt: 130, syscall.SIGHUP: 129} {
		// Tests started with nohup or in the background pass that on.
		if ossignal.Ignored(signal) {
			continue
		}
		ingest, said := startIngest(t, server.url, `{name: "a", wait: true}`)
		require.Eventually(t, func() bool { return last() != before }, time.Minute, 20*time.Millisecond, said)
		before = last()
		require.NoError(t, ingest.Process.Signal(signal))
		_ = ingest.Wait()
		assert.Equal(t, code, ingest.ProcessState.ExitCode(), said.String())
		assert.Equal(t, "cancelled cancelled ", p.ended(before))
	}

	// One that is killed as it writes.
	ingest, _ := startIngest(t, server.url, `{name: "a", assets: 20000}`)
	require.Eventually(t, func() bool { return p.assets("a") > 50 }, time.Minute, 10*time.Millisecond)
	require.NoError(t, ingest.Process.Kill())
	_ = ingest.Wait()
	killed := last()
	require.NotEqual(t, before, killed)
	time.Sleep(3 * time.Second)
	assert.Equal(t, "running running ", p.ended(killed), "it may only be out of reach")
	assert.Less(t, p.assets("a"), 20_000)
	_, err := db.Exec(t.Context(), `UPDATE ingestion_job_runs SET updated_at = NOW() - INTERVAL '16 minutes' WHERE id = $1`, killed)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return p.ended(killed) == "failed failed Marmot heard nothing more from the machine that ran this, so it was probably stopped. Run it again"
	}, 20*time.Second, 50*time.Millisecond, p.ended(killed))

	ingest, said := startIngest(t, server.url, `{name: "a", assets: 5}`)
	require.NoError(t, ingest.Wait(), said.String())
	assert.Equal(t, 5, p.assets("a"))
	assert.Equal(t, "succeeded completed ", p.ended(last()))
}

func TestAnIngestStopsWhenMarmotHasEndedItsRunAndNotForAnOlderServer(t *testing.T) {
	for status, stops := range map[int]bool{http.StatusConflict: true, http.StatusNotFound: false, http.StatusMethodNotAllowed: false, http.StatusInternalServerError: false} {
		var asked atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, apiRunsRenew, r.URL.Path)
			asked.Add(1)
			w.WriteHeader(status)
		}))
		client, err := newAPIClient(server.URL, "", false)
		require.NoError(t, err)
		client.renewEvery = 10 * time.Millisecond
		ctx, stop := client.keepRun(t.Context(), "r")
		require.Eventually(t, func() bool { return ctx.Err() != nil || asked.Load() > 3 }, 10*time.Second, time.Millisecond)
		if stops {
			require.ErrorIs(t, context.Cause(ctx), errRunEnded)
		} else {
			require.NoError(t, ctx.Err(), "%d", status)
		}
		stop()
		server.Close()
	}
}

// A server that is back after a while soon ends the runs it did not hear of.
func TestAnIngestSaysSoonAgainThatItGoesOnWhenNobodyHeardIt(t *testing.T) {
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "", false)
	require.NoError(t, err)
	client.renewEvery = time.Hour
	_, stop := client.keepRun(t.Context(), "r")
	defer stop()
	require.Eventually(t, func() bool { return asked.Load() == 2 }, 20*time.Second, 50*time.Millisecond)
}

// A laptop that wakes up may send what it read before its next sign.
func TestAnIngestWhoseRunHasEndedSaysSoInPlainWords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(map[string]int{apiRunsRenew: http.StatusConflict}[r.URL.Path])
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "", false)
	require.NoError(t, err)
	refused := &statusError{code: http.StatusBadRequest, reason: "this run has already ended"}
	assert.Equal(t, errRunEnded, client.whyStopped(t.Context(), "r", refused))
	server.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	assert.Equal(t, refused, client.whyStopped(t.Context(), "r", refused))
}

// Somebody who cancels a run in Marmot is not a machine that slept.
func TestAnIngestWhoseRunWasCancelledSaysSo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"This run was cancelled","code":"cancelled"}`))
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "", false)
	require.NoError(t, err)
	ctx, stop := client.keepRun(t.Context(), "r")
	defer stop()
	require.Error(t, ctx.Err())
	for _, said := range []error{context.Cause(ctx), client.whyStopped(t.Context(), "r", errRunEnded)} {
		assert.Contains(t, said.Error(), "Somebody cancelled this run")
		assert.NotContains(t, said.Error(), "15 minutes")
	}
}

// The 15 minutes are named only when the server says that silence ended the run, as it may also have been completed elsewhere or cleaned up.
func TestAnIngestSaysOnlyWhatIsKnownOfItsEnd(t *testing.T) {
	for body, silence := range map[string]bool{``: false, `{"error":"This run has already ended","code":"ended"}`: false, `{"error":"This run has already ended","code":"silent"}`: true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(body))
		}))
		client, err := newAPIClient(server.URL, "", false)
		require.NoError(t, err)
		said := client.whyStopped(t.Context(), "r", assert.AnError).Error()
		server.Close()
		if silence {
			assert.Contains(t, said, "15 minutes")
		} else {
			assert.Equal(t, "This run has already ended in Marmot, so it stops here. Run it again if you still need it", said, body)
		}
	}
}

// The server takes nothing in while somebody has removed what an earlier run did not find, and answers before the client gives up.
func TestAnIngestSendsItsBatchAgainWhenToldToWait(t *testing.T) {
	again := batchAgain
	batchAgain = time.Millisecond
	defer func() { batchAgain = again }()
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, string(body))
		if len(sent) < 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"Send it again","code":"wait"}`)
			return
		}
		_, _ = io.WriteString(w, `{"warnings":["done"]}`)
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "", false)
	require.NoError(t, err)
	got, err := client.batchCreateAssets(t.Context(), BatchCreateRequest{RunID: "r"})
	require.NoError(t, err)
	assert.Equal(t, []string{"done"}, got.Warnings)
	require.Len(t, sent, 4)
	assert.Equal(t, sent[0], sent[3])

	sent = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.batchCreateAssets(ctx, BatchCreateRequest{RunID: "r"})
	require.ErrorIs(t, err, context.Canceled)
}
