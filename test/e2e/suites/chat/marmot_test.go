//go:build e2e

package chat

import (
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// startMarmot starts a Marmot of the test's own with env added to its settings, and returns its first admin. It ends with the test.
func startMarmot(t *testing.T, bin string, env ...string) *harness.Client {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	port, replicas, dir := freePort(t), "127.0.0.1:"+freePort(t), t.TempDir()
	url, path := "http://127.0.0.1:"+port, filepath.Join(dir, "marmot.log")
	log, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(bin, "run")
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	cmd.Env = append(append(os.Environ(), "MARMOT_DATABASE_HOST=127.0.0.1", "MARMOT_DATABASE_PORT="+fx.Port(t, "db", 5432), "MARMOT_DATABASE_USER=marmot", "MARMOT_DATABASE_PASSWORD=marmot",
		"MARMOT_DATABASE_NAME=marmot", "MARMOT_DATABASE_SSLMODE=disable", "MARMOT_SERVER_ENCRYPTION_KEY="+base64.StdEncoding.EncodeToString(key),
		"MARMOT_AUTH_SETUP_LINK=false", "MARMOT_TELEMETRY_ENABLED=false", "MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_UPDATES_ENABLED=false",
		"MARMOT_SERVER_HOST=127.0.0.1", "MARMOT_SERVER_PORT="+port, "MARMOT_SERVER_ROOT_URL="+url,
		"MARMOT_QUERY_SERVE_LISTEN_ADDRESS="+replicas, "MARMOT_QUERY_SERVE_REPLICA_ADDRESS="+replicas), env...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting Marmot: %v", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		// Told to stop rather than killed, so that it closes its connection to Slack.
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
			t.Error("Marmot did not stop within 30s")
		}
		if t.Failed() {
			t.Logf("the end of Marmot's log:\n%s", tail(path))
		}
	})
	harness.Until(t, 90*time.Second, "Marmot answering", func() bool {
		select {
		case <-exited:
			t.Fatalf("Marmot exited:\n%s", tail(path))
		default:
		}
		resp, err := http.Get(url + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	token, err := harness.Login(url, "admin", "admin")
	if err != nil {
		t.Fatalf("signing in to a new Marmot: %v", err)
	}
	admin := harness.NewClientAt(t, url, token)
	var next struct {
		AccessToken string `json:"access_token"`
	}
	admin.JSON(t, http.MethodPost, "/api/v1/users/update-password", map[string]string{"new_password": "E2e-own-Pw1!"}, http.StatusOK, &next)
	if next.AccessToken == "" {
		t.Fatal("changing the first admin's password returned no token")
	}
	admin.Token = next.AccessToken
	return admin
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

func tail(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return string(raw[max(0, len(raw)-6000):])
}
