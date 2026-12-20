//go:build e2e

// Package confluent tests the confluent plugin against a Redpanda broker set up like a Confluent Cloud cluster (TLS with SASL/PLAIN on its client listener): it seeds a user and topics, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, checks a second run changes nothing and that deleting a topic removes its asset, and checks that the config the plugin's form offers is enough to connect.
package confluent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/plugins/kafka/tooltest"
)

// tlsDir is where the test writes the broker's certificate and the CA that signs it; compose.yml mounts it into the broker and stack.env points Marmot's SSL_CERT_DIR at it.
const tlsDir = "/tmp/marmot-e2e-confluent-tls"

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-confluent")

var fx = harness.NewFixture("confluent")

var setupOnce sync.Once

func TestMain(m *testing.M) {
	// P2-19: the broker advertises the host port it is published on, so the test picks a free one for compose.yml instead of a fixed port two stacks would share.
	if os.Getenv("E2E_CONFLUENT_PORT") == "" {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		os.Setenv("E2E_CONFLUENT_PORT", strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
		l.Close()
	}
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func writePEM(t *testing.T, name, kind string, der []byte) {
	t.Helper()
	b := pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
	if err := os.WriteFile(filepath.Join(tlsDir, name), b, 0o644); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}
}

// writeCerts makes a throwaway CA and a server certificate for 127.0.0.1 signed by it.
func writeCerts(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(tlsDir, 0o755); err != nil {
		t.Fatalf("creating %s: %v", tlsDir, err)
	}
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "marmot e2e confluent CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("creating CA: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("creating server certificate: %v", err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	writePEM(t, "ca.crt", "CERTIFICATE", caDER)
	writePEM(t, "server.crt", "CERTIFICATE", leafDER)
	writePEM(t, "server.key", "PRIVATE KEY", keyDER)
}

func script(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "redpanda", fx.File(t, file), "sh", "-s")
}

func setup(t *testing.T) *harness.Client {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	setupOnce.Do(func() {
		writeCerts(t)
		fx.Up(t)
		script(t, "fixture/seed.sh")
		if harness.Breaking() {
			script(t, "fixture/break.sh")
		}
	})
	fx.Up(t)
	return c
}

// waitTopicGone waits for a deleted topic to leave the broker's topic list. It waits on the fixture, never on an assertion.
func waitTopicGone(t *testing.T, topic string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		found := false
		for _, line := range strings.Split(fx.Exec(t, "redpanda", nil, "rpk", "topic", "list"), "\n") {
			if f := strings.Fields(line); len(f) > 0 && f[0] == topic {
				found = true
			}
		}
		if !found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("topic %s still listed 60s after deletion", topic)
		}
		time.Sleep(time.Second)
	}
}

// TestConfluentFormConfig gives the pipeline only what the confluent plugin's form offers (bootstrap servers and the API key and secret), as a Confluent Cloud user would, and expects the topics, because the form hides the TLS and SASL settings Confluent Cloud fixes.
func TestConfluentFormConfig(t *testing.T) {
	c := setup(t)
	z := harness.UniqueName("e2e-confluent-form")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": z})
	p := c.CreatePipeline(t, harness.UniqueName("e2e-confluent-form"), "confluent", map[string]any{
		"bootstrap_servers": "127.0.0.1:" + fx.Port(t, "redpanda", 18224),
		"authentication":    map[string]any{"username": "marmot", "password": "marmot-secret"},
		"zone":              z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
}

// TestConfluent runs last because its removal step deletes a topic the other test expects. It spells out the SASL settings the form hides, so it checks discovery over TLS and SASL/PLAIN itself.
func TestConfluent(t *testing.T) {
	c := setup(t)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	p := c.CreatePipeline(t, harness.UniqueName("e2e-confluent"), "confluent", map[string]any{
		"bootstrap_servers": "127.0.0.1:" + fx.Port(t, "redpanda", 18224),
		"authentication":    map[string]any{"type": "sasl_ssl", "mechanism": "PLAIN", "username": "marmot", "password": "marmot-secret"},
		"zone":              zone,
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

	// Removal: delete one topic; its asset goes.
	script(t, "fixture/remove.sh")
	waitTopicGone(t, "customers")
	gone := "mrn://asset/topic/kafka@" + zone + "/customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a topic deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestConfluentTools runs last, since it changes the retention and partition count of orders, which the other tests expect as seeded. It gives the plugin only what its form offers, so the tools and the trigger connect over TLS with SASL/PLAIN as discovery does; the plugin process trusts the test CA through SSL_CERT_DIR. See package tooltest for what it checks.
func TestConfluentTools(t *testing.T) {
	setup(t)
	script(t, "fixture/tools.sh")
	rpk := func(t *testing.T, args ...string) string {
		return fx.Exec(t, "redpanda", nil, append([]string{"rpk"}, args...)...)
	}
	tooltest.Run(t, tooltest.Env{
		PluginDir:   fx.Path("../../../../plugins/confluent"),
		ToolcallDir: fx.Path("../kafka/fixture/toolcall"),
		ProcessEnv:  []string{"SSL_CERT_DIR=" + tlsDir},
		Config: map[string]any{
			"bootstrap_servers": "127.0.0.1:" + fx.Port(t, "redpanda", 18224),
			"authentication":    map[string]any{"username": "marmot", "password": "marmot-secret"},
		},
		Topic:      "orders",
		Partitions: 3,
		Group:      "e2e-billing",
		Lag:        30,
		Retention: func(t *testing.T) string {
			for _, line := range strings.Split(rpk(t, "topic", "describe", "orders", "-c"), "\n") {
				if f := strings.Fields(line); len(f) >= 2 && f[0] == "retention.ms" {
					return f[1]
				}
			}
			t.Fatalf("rpk reported no retention.ms for orders")
			return ""
		},
		PartitionCount: func(t *testing.T) int {
			for _, line := range strings.Split(rpk(t, "topic", "describe", "orders", "-s"), "\n") {
				if f := strings.Fields(line); len(f) == 2 && f[0] == "PARTITIONS" {
					if n, err := strconv.Atoi(f[1]); err == nil {
						return n
					}
				}
			}
			t.Fatalf("rpk reported no partition count for orders")
			return 0
		},
	})
}
