//go:build e2e

// Package nats tests the nats plugin: it seeds JetStream streams, a durable consumer and messages from fixture/seed.json into a real NATS server, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a stream removes its asset.
package nats

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-nats")

var fx = harness.NewFixture("nats")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// natsConn is just enough of the NATS text protocol to send JetStream API requests: the suite has no dependencies, and the server image ships no CLI.
type natsConn struct {
	conn net.Conn
	r    *bufio.Reader
	sid  int
}

func dial(t *testing.T, addr string) *natsConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		t.Fatalf("connecting to NATS at %s: %v", addr, err)
	}
	n := &natsConn{conn: conn, r: bufio.NewReader(conn)}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	if line := n.line(t); !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("NATS greeted with %q", line)
	}
	n.write(t, "CONNECT {\"verbose\":false,\"pedantic\":false,\"headers\":false}\r\nPING\r\n")
	for {
		switch line := n.line(t); {
		case line == "PONG":
			return n
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("NATS refused the connection: %s", line)
		}
	}
}

func (n *natsConn) write(t *testing.T, s string) {
	t.Helper()
	if _, err := n.conn.Write([]byte(s)); err != nil {
		t.Fatalf("writing to NATS: %v", err)
	}
}

func (n *natsConn) line(t *testing.T) string {
	t.Helper()
	s, err := n.r.ReadString('\n')
	if err != nil {
		t.Fatalf("reading from NATS: %v", err)
	}
	return strings.TrimRight(s, "\r\n")
}

// request publishes payload to subject and returns the single reply.
func (n *natsConn) request(t *testing.T, subject string, payload []byte) []byte {
	t.Helper()
	n.sid++
	inbox := fmt.Sprintf("_INBOX.e2e.%d", n.sid)
	n.write(t, fmt.Sprintf("SUB %s %d\r\nUNSUB %d 1\r\nPUB %s %s %d\r\n%s\r\n", inbox, n.sid, n.sid, subject, inbox, len(payload), payload))
	for {
		line := n.line(t)
		switch {
		case line == "PING":
			n.write(t, "PONG\r\n")
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("NATS error on %s: %s", subject, line)
		case strings.HasPrefix(line, "MSG "):
			f := strings.Fields(line)
			size, err := strconv.Atoi(f[len(f)-1])
			if err != nil {
				t.Fatalf("bad MSG line %q", line)
			}
			buf := make([]byte, size+2)
			if _, err := io.ReadFull(n.r, buf); err != nil {
				t.Fatalf("reading reply to %s: %v", subject, err)
			}
			return buf[:size]
		}
	}
}

// api sends a JetStream API request, or a message to a stream subject (whose reply is a publish ack), and fails the test on an error reply.
func (n *natsConn) api(t *testing.T, subject string, body any) {
	t.Helper()
	var raw []byte
	switch b := body.(type) {
	case nil:
	case []byte:
		raw = b
	default:
		var err error
		if raw, err = json.Marshal(b); err != nil {
			t.Fatalf("encoding %s: %v", subject, err)
		}
	}
	var resp struct {
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	reply := n.request(t, subject, raw)
	if err := json.Unmarshal(reply, &resp); err != nil {
		t.Fatalf("%s replied %s", subject, reply)
	}
	if resp.Error != nil {
		t.Fatalf("%s: %s", subject, resp.Error.Description)
	}
}

type seed struct {
	Streams   []map[string]any `json:"streams"`
	Consumers []struct {
		Stream string         `json:"stream"`
		Config map[string]any `json:"config"`
	} `json:"consumers"`
	Messages []struct {
		Subject string `json:"subject"`
		Data    string `json:"data"`
	} `json:"messages"`
	DeleteStreams []string `json:"delete_streams"`
}

// apply seeds one fixture file: streams, then consumers, then messages (each acknowledged by JetStream), then deletions.
func apply(t *testing.T, n *natsConn, file string) {
	t.Helper()
	var s seed
	if err := json.Unmarshal(fx.File(t, file), &s); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, st := range s.Streams {
		n.api(t, "$JS.API.STREAM.CREATE."+st["name"].(string), st)
	}
	for _, c := range s.Consumers {
		durable := c.Config["durable_name"].(string)
		n.api(t, "$JS.API.CONSUMER.CREATE."+c.Stream+"."+durable, map[string]any{"stream_name": c.Stream, "config": c.Config})
	}
	for _, m := range s.Messages {
		n.api(t, m.Subject, []byte(m.Data))
	}
	for _, name := range s.DeleteStreams {
		n.api(t, "$JS.API.STREAM.DELETE."+name, nil)
	}
}

func seedAndPipeline(t *testing.T, c *harness.Client) (*harness.Expected, int) {
	t.Helper()
	fx.Up(t)
	port := fx.Port(t, "nats", 4222)
	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})
	return want, portNum
}

func TestNATS(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	want, port := seedAndPipeline(t, c)

	n := dial(t, "127.0.0.1:"+strconv.Itoa(port))
	apply(t, n, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, n, "fixture/break.json")
	}

	// tls is set false explicitly: the plaintext server needs it, and TestNATSTLSDefault covers leaving it out.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-nats"), "nats", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete one stream; its asset goes.
	apply(t, n, "fixture/remove.json")
	gone := "mrn://asset/stream/nats@" + zone + "/events"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a stream deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestNATSTLSDefault checks the documented default of tls (true in the config spec): a pipeline that leaves tls out must try TLS, so against this plaintext server its run fails.
func TestNATSTLSDefault(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	_, port := seedAndPipeline(t, c)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-nats-tls"), "nats", map[string]any{
		"host": "127.0.0.1", "port": port, "zone": harness.UniqueName("e2e-nats-tls"),
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	if run.Status != "failed" {
		t.Errorf("a pipeline without tls ran %s against a plaintext server; the config spec documents tls as default true, so it should have tried TLS and failed", run.Status)
	}
}
