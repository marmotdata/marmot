//go:build e2e

package plugintools

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/harness/infra"
)

// build builds a Go program of this suite to path.
func build(t *testing.T, path, program string) {
	t.Helper()
	buildIn(t, filepath.Join(harness.Root(), "suites", "plugin-tools", program), path)
}

// buildIn builds the Go program in dir to path. It is static, so the same binary runs in the Alpine image.
func buildIn(t *testing.T, dir, path string) {
	t.Helper()
	program := filepath.Base(dir)
	cmd := exec.Command("go", "build", "-tags", "e2e", "-o", path, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		if infra.Is(string(out)) {
			t.Skipf("%s building %s: %v\n%s", harness.InfraPrefix, program, err, out)
		}
		t.Fatalf("building %s: %v\n%s", program, err, out)
	}
	// Marmot refuses a plugin others can change, and one it cannot run.
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func newKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

// settings are what every Marmot of this suite is started with: the database and key given, and nothing that reaches the internet.
func settings(dbHost, dbPort, database, key string) []string {
	return []string{
		"MARMOT_DATABASE_HOST=" + dbHost, "MARMOT_DATABASE_PORT=" + dbPort, "MARMOT_DATABASE_USER=marmot", "MARMOT_DATABASE_PASSWORD=marmot",
		"MARMOT_DATABASE_NAME=" + database, "MARMOT_DATABASE_SSLMODE=disable", "MARMOT_SERVER_ENCRYPTION_KEY=" + key,
		"MARMOT_AUTH_SETUP_LINK=false", "MARMOT_TELEMETRY_ENABLED=false", "MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_UPDATES_ENABLED=false",
	}
}

// server is one Marmot process the test started.
type server struct {
	name, url string
	env       []string
	log       string
	cmd       *exec.Cmd
	exited    chan struct{}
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

// newServer describes a server on ports of its own. The servers of one Marmot share env and the plugins folder in it.
func newServer(t *testing.T, name, dir string, env []string) *server {
	t.Helper()
	port, replicas := freePort(t), "127.0.0.1:"+freePort(t)
	s := &server{name: name, url: "http://127.0.0.1:" + port, log: filepath.Join(dir, name+".log")}
	s.env = append(append([]string{}, env...), "MARMOT_SERVER_HOST=127.0.0.1", "MARMOT_SERVER_PORT="+port, "MARMOT_SERVER_ROOT_URL="+s.url,
		"MARMOT_QUERY_SERVE_LISTEN_ADDRESS="+replicas, "MARMOT_QUERY_SERVE_REPLICA_ADDRESS="+replicas)
	t.Cleanup(func() {
		s.kill(t)
		if t.Failed() {
			t.Logf("the end of %s's log:\n%s", name, tail(s.log))
		}
	})
	return s
}

func tail(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return string(raw[max(0, len(raw)-6000):])
}

func (s *server) start(t *testing.T, bin string) {
	t.Helper()
	log, err := os.OpenFile(s.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	s.cmd = exec.Command(bin, "run")
	s.cmd.Dir = filepath.Dir(s.log)
	s.cmd.Env = append(os.Environ(), s.env...)
	s.cmd.Stdout, s.cmd.Stderr = log, log
	if err := s.cmd.Start(); err != nil {
		t.Fatalf("starting %s: %v", s.name, err)
	}
	s.exited = make(chan struct{})
	go func(cmd *exec.Cmd, exited chan struct{}) { _ = cmd.Wait(); close(exited) }(s.cmd, s.exited)
	harness.Until(t, 90*time.Second, s.name+" answering", func() bool {
		select {
		case <-s.exited:
			t.Fatalf("%s exited:\n%s", s.name, tail(s.log))
		default:
		}
		return ready(s.url)
	})
}

// kill ends the server the way a crash does: it gets no chance to hand anything over.
func (s *server) kill(t *testing.T) {
	t.Helper()
	if s.cmd == nil {
		return
	}
	_ = s.cmd.Process.Kill()
	<-s.exited
	s.cmd = nil
}

func ready(url string) bool {
	resp, err := http.Get(url + "/readyz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// signInFirstAdmin signs in as the admin of a new Marmot without setup links and gives them a password of their own.
func signInFirstAdmin(t *testing.T, url string) *harness.Client {
	t.Helper()
	token, err := harness.Login(url, "admin", "admin")
	if err != nil {
		t.Fatalf("signing in to a new Marmot: %v", err)
	}
	c := harness.NewClientAt(t, url, token)
	var next struct {
		AccessToken string `json:"access_token"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/users/update-password", map[string]string{"new_password": "E2e-own-Pw1!"}, http.StatusOK, &next)
	if next.AccessToken == "" {
		t.Fatal("changing the first admin's password returned no token")
	}
	c.Token = next.AccessToken
	return c
}

// on is the same person at another server.
func on(t *testing.T, s *server, c *harness.Client) *harness.Client {
	return harness.NewClientAt(t, s.url, c.Token)
}

// said is what an MCP tool answered.
type said struct {
	text   string
	failed bool
}

// mcp calls one of Marmot's MCP tools as the person c is signed in as, or with its API key.
func mcp(t *testing.T, c *harness.Client, tool string, args map[string]any) said {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.T.URL+"/api/v1/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	} else {
		req.Header.Set("X-API-Key", c.T.APIKey)
	}
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("MCP %s: %v", tool, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("MCP %s: %d %v: %s", tool, resp.StatusCode, err, raw)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			raw = []byte(data)
		}
	}
	var answer struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != nil {
		t.Fatalf("MCP %s: %v: %s", tool, err, raw)
	}
	out := said{failed: answer.Result.IsError}
	for _, c := range answer.Result.Content {
		out.text += c.Text
	}
	return out
}

func docker(t *testing.T, stdin []byte, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("docker", args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("docker %s: %w\n%s", args[0], err, out)
	}
	return string(out), err
}
