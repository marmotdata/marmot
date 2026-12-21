//go:build e2e

// Package salesforce runs the salesforce plugin through Marmot against a WireMock fake of Salesforce's OAuth token endpoint at login.salesforce.com and an org's REST API at its My Domain instance, built from Salesforce's REST API and Analytics REST API references and reached through the stack's fail-closed HTTPS proxy, since both are HTTPS on the vendor's domain. It signs in with the JWT bearer flow and a key made for the run, checks what lands against expected.json, then that a second run changes nothing, that a run with the org unreachable withdraws nothing and that an object the org stops listing is removed with its edges.
package salesforce

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-salesforce")

var fx = harness.NewFixture("salesforce")

const (
	login    = "login.salesforce.com"
	instance = "e2e-shop.my.salesforce.com"
)

func TestSalesforce(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating the connected app key: %v", err)
	}
	privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: mustPKCS8(t, key)}))

	p := c.CreatePipeline(t, harness.UniqueName("e2e-salesforce"), "salesforce", map[string]any{
		"client_id": "3MVG9e2e.fake.consumer.key", "username": "e2e.integration@example.com", "private_key": privateKey,
		"standard_objects":  []string{"Account", "Contact", "Case", "Lead"},
		"include_knowledge": true, "include_reports": true,
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, login, instance)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the org unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, instance))

	// Removal: Invoice__c leaves describeGlobal, so it is not described; it goes with its edges from Account and to the Open invoices report.
	px.Load(t, fx.Path("fixture/remove"), nil)
	invoice := "mrn://asset/table/salesforce@" + zone + "/invoice__c"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an object disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(invoice), invoice)
	px.RequireAllMatched(t, login, instance)
}

func mustPKCS8(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("encoding the connected app key: %v", err)
	}
	return der
}
