//go:build e2e

// Package ldap tests the ldap plugin against a real OpenLDAP 2.6 seeded from fixture/seed.ldif. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then that a second run changes nothing, that the member tools work against the real server over the plugin protocol with fixture/toolcall, that a run with the server unreachable withdraws nothing, that a group deleted from the directory is removed, that a renamed group keeps its asset and that a group moved to another unit keeps its asset and loses the CONTAINS edge from its old unit.
package ldap

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-ldap")

var fx = harness.NewFixture("ldap")

const (
	suffix   = "dc=e2e,dc=example"
	adminDN  = "cn=admin," + suffix
	password = "e2e-password"
	sreDN    = "cn=SRE,ou=Engineering,ou=Groups," + suffix
	devsDN   = "cn=developers,ou=Groups," + suffix
	linusDN  = "uid=linus,ou=People," + suffix
	// dataPlatformDN and dataEngineeringDN are the group fixture/rename.ldif renames, before and after.
	dataPlatformDN    = "cn=Data Platform,ou=Groups," + suffix
	dataEngineeringDN = "cn=Data Engineering,ou=Groups," + suffix
)

// idEntries maps each expected.json placeholder to the entry whose entryUUID fills it. The server assigns entryUUIDs when the seed is loaded, so they differ on every run and are read back from the directory.
var idEntries = map[string]string{
	"UUID_PEOPLE":        "ou=People," + suffix,
	"UUID_GROUPS":        "ou=Groups," + suffix,
	"UUID_ENGINEERING":   "ou=Engineering,ou=Groups," + suffix,
	"UUID_SRE":           sreDN,
	"UUID_PLATFORM":      "cn=Platform,ou=Engineering,ou=Groups," + suffix,
	"UUID_DATA_PLATFORM": dataPlatformDN,
	"UUID_DEVELOPERS":    devsDN,
	"UUID_FINANCE":       "cn=Finance,ou=Groups," + suffix,
}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// ldapmodify applies an LDIF file from the fixture inside the container; add says the file holds new entries.
func ldapmodify(t *testing.T, file string, add bool) {
	t.Helper()
	cmd := []string{"ldapmodify", "-x", "-H", "ldap://127.0.0.1:3890", "-D", adminDN, "-w", password}
	if add {
		cmd = append(cmd, "-a")
	}
	fx.Exec(t, "openldap", fx.File(t, file), cmd...)
}

// members reads a group's member attribute straight from the server.
func members(t *testing.T, group string) string {
	t.Helper()
	return fx.Exec(t, "openldap", nil, "ldapsearch", "-x", "-LLL", "-o", "ldif-wrap=no", "-H", "ldap://127.0.0.1:3890", "-D", adminDN, "-w", password, "-b", group, "-s", "base", "member")
}

// entryUUID reads an entry's entryUUID straight from the server.
func entryUUID(t *testing.T, dn string) string {
	t.Helper()
	out := fx.Exec(t, "openldap", nil, "ldapsearch", "-x", "-LLL", "-o", "ldif-wrap=no", "-H", "ldap://127.0.0.1:3890", "-D", adminDN, "-w", password, "-b", dn, "-s", "base", "entryUUID")
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "entryUUID: "); ok && v != "" {
			return v
		}
	}
	t.Fatalf("%s has no entryUUID:\n%s", dn, out)
	return ""
}

func TestLDAP(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	ldapmodify(t, "fixture/seed.ldif", true)
	if harness.Breaking() {
		ldapmodify(t, "fixture/break.ldif", false)
	}
	vars := map[string]string{"ZONE": zone}
	for name, dn := range idEntries {
		vars[name] = entryUUID(t, dn)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	config := map[string]any{
		"url": "ldap://127.0.0.1:" + fx.Port(t, "openldap", 3890), "start_tls": false, "base_dn": suffix,
		"bind_dn": adminDN, "bind_password": password, "include_members": true, "zone": zone, "tags": []string{"e2e"},
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-ldap"), "ldap", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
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

	t.Run("Tools", func(t *testing.T) { testTools(t, config) })

	// Source down: with the server unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: Finance leaves the directory, so its asset and the CONTAINS edge to it go.
	ldapmodify(t, "fixture/remove.ldif", false)
	gone := "mrn://asset/group/ldap@" + zone + "/" + vars["UUID_FINANCE"]
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after Finance was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	afterRemoval := want.Without(gone)
	harness.AssertCatalog(t, c, afterRemoval, gone)

	var afterRename *harness.Expected
	t.Run("Rename", func(t *testing.T) { afterRename = testRename(t, c, p, afterRemoval, vars) })
	if afterRename == nil {
		return
	}
	t.Run("Move", func(t *testing.T) { testMove(t, c, p, afterRename, vars) })
}

// testRename renames Data Platform to Data Engineering, then checks that the next run updates the same asset in place: same MRN, new name and DN, the same lineage, and nothing created or withdrawn. It returns the catalog it expects after the rename.
func testRename(t *testing.T, c *harness.Client, p *harness.Pipeline, before *harness.Expected, vars map[string]string) *harness.Expected {
	ldapmodify(t, "fixture/rename.ldif", false)
	if got := entryUUID(t, dataEngineeringDN); got != vars["UUID_DATA_PLATFORM"] {
		t.Fatalf("the server gave the renamed group entryUUID %s, not its old %s, so the rename cannot test anything", got, vars["UUID_DATA_PLATFORM"])
	}

	mrn := "mrn://asset/group/ldap@" + zone + "/" + vars["UUID_DATA_PLATFORM"]
	want := &harness.Expected{Plugin: before.Plugin, Lineage: before.Lineage}
	renamed := false
	for _, a := range before.Assets {
		if a.MRN == mrn {
			a.Name = "Data Engineering"
			metadata := map[string]any{}
			for k, v := range a.Metadata {
				metadata[k] = v
			}
			metadata["dn"] = dataEngineeringDN
			a.Metadata = metadata
			renamed = true
		}
		want.Assets = append(want.Assets, a)
	}
	if !renamed {
		t.Fatalf("expected.json has no asset %s", mrn)
	}

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	if run.AssetsCreated != 0 || run.AssetsDeleted != 0 {
		t.Errorf("run after the rename created %d and deleted %d assets, want neither", run.AssetsCreated, run.AssetsDeleted)
	}
	updated := false
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType != "asset" {
			continue
		}
		if ent.Status == "created" || ent.Status == "deleted" {
			t.Errorf("run after the rename recorded asset %s as %s", ent.EntityMRN, ent.Status)
		}
		if ent.EntityMRN == mrn && ent.Status == "updated" {
			updated = true
		}
	}
	if !updated {
		t.Errorf("run after the rename did not record %s as updated", mrn)
	}
	harness.AssertCatalog(t, c, want)
	return want
}

// testMove moves developers from Groups into Engineering, then checks that the next run keeps its asset with the new DN, removes the CONTAINS edge from Groups that it no longer sends and records that edge as deleted, and adds the one from Engineering.
func testMove(t *testing.T, c *harness.Client, p *harness.Pipeline, before *harness.Expected, vars map[string]string) {
	ldapmodify(t, "fixture/move.ldif", false)
	movedDN := "cn=developers,ou=Engineering,ou=Groups," + suffix
	if got := entryUUID(t, movedDN); got != vars["UUID_DEVELOPERS"] {
		t.Fatalf("the server gave the moved group entryUUID %s, not its old %s, so the move cannot test anything", got, vars["UUID_DEVELOPERS"])
	}

	groups := "mrn://asset/organizationalunit/ldap@" + zone + "/" + vars["UUID_GROUPS"]
	engineering := "mrn://asset/organizationalunit/ldap@" + zone + "/" + vars["UUID_ENGINEERING"]
	mrn := "mrn://asset/group/ldap@" + zone + "/" + vars["UUID_DEVELOPERS"]
	want := &harness.Expected{Plugin: before.Plugin}
	moved := false
	for _, a := range before.Assets {
		if a.MRN == mrn {
			metadata := map[string]any{}
			for k, v := range a.Metadata {
				metadata[k] = v
			}
			metadata["dn"] = movedDN
			a.Metadata = metadata
			moved = true
		}
		want.Assets = append(want.Assets, a)
	}
	if !moved {
		t.Fatalf("expected.json has no asset %s", mrn)
	}
	for _, l := range before.Lineage {
		if l.Source == groups && l.Target == mrn && l.Type == "CONTAINS" {
			l.Source = engineering
		}
		want.Lineage = append(want.Lineage, l)
	}

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	if run.AssetsCreated != 0 || run.AssetsDeleted != 0 || run.LineageCreated != 1 {
		t.Errorf("run after the move created %d and deleted %d assets and created %d edges, want 0, 0 and 1", run.AssetsCreated, run.AssetsDeleted, run.LineageCreated)
	}
	withdrawn := "lineage:contains:" + groups + " -> " + mrn
	deleted := false
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType == "lineage" && ent.Status == "deleted" {
			if ent.EntityMRN != withdrawn {
				t.Errorf("run after the move deleted edge %s, want only %s", ent.EntityMRN, withdrawn)
			}
			deleted = true
		}
	}
	if !deleted {
		t.Errorf("run after the move did not record %s as deleted", withdrawn)
	}
	harness.AssertCatalog(t, c, want)
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-ldap")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/ldap")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string `json:"target"`
		Precondition string `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture/toolcall %s: %v\n%s", op, err, stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("fixture/toolcall %s answered %s: %v", op, out, err)
	}
	return a
}

func toolRequest(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// testTools lists a posixGroup's members, refuses a change outside the allow-list and on a stale precondition, adds Linus to SRE by sign-in name and undoes it, all against the real server.
func testTools(t *testing.T, base map[string]any) {
	binary := buildPlugin(t)
	add := map[string]any{"group_dn": sreDN, "member": "linus"}

	// Without tools.write_groups, no change is planned.
	denied := call(t, binary, base, "plan", toolRequest("add_group_member", add, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("add_group_member without write_groups answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	config := map[string]any{}
	for k, v := range base {
		config[k] = v
	}
	config["tools"] = map[string]any{"read_groups": []any{devsDN}, "write_groups": []any{sreDN}}

	list := call(t, binary, config, "execute", toolRequest("list_group_members", map[string]any{"group_dn": devsDN}, ""))
	if list.Error != "" {
		t.Fatalf("list_group_members: %s", list.Error)
	}
	if !list.Result.Untrusted {
		t.Errorf("list_group_members output is not marked untrusted")
	}
	wantList := `{"group_dn":"cn=developers,ou=Groups,dc=e2e,dc=example","group":"developers","members":[` +
		`{"dn":"uid=ada,ou=People,dc=e2e,dc=example","display_name":"Ada Lovelace","mail":"ada@e2e.example"},` +
		`{"dn":"uid=grace,ou=People,dc=e2e,dc=example","display_name":"Rear Admiral Hopper","mail":"grace@e2e.example"}]}`
	if string(list.Result.Output) != wantList {
		t.Errorf("list_group_members for developers: %s, want %s", list.Result.Output, wantList)
	}

	plan := call(t, binary, config, "plan", toolRequest("add_group_member", add, ""))
	if plan.Error != "" {
		t.Fatalf("planning add_group_member: %s", plan.Error)
	}
	if plan.Plan.Target != "group/"+sreDN+"/member/"+linusDN {
		t.Errorf("add_group_member targets %s", plan.Plan.Target)
	}
	stale := call(t, binary, config, "execute", toolRequest("add_group_member", add, "sha256:0000"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if strings.Contains(members(t, sreDN), linusDN) {
		t.Fatalf("Linus is in SRE before the planned execution")
	}
	done := call(t, binary, config, "execute", toolRequest("add_group_member", add, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing add_group_member: %s", done.Error)
	}
	if !strings.Contains(members(t, sreDN), linusDN) {
		t.Fatalf("Linus is not in SRE after add_group_member:\n%s", members(t, sreDN))
	}

	undo := done.Result.Undo
	if undo == nil || undo.Tool != "remove_group_member" {
		t.Fatalf("add_group_member gave no remove_group_member undo: %+v", undo)
	}
	undoPlan := call(t, binary, config, "plan", toolRequest(undo.Tool, undo.Params, ""))
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s", undoPlan.Error)
	}
	undone := call(t, binary, config, "execute", toolRequest(undo.Tool, undo.Params, undoPlan.Plan.Precondition))
	if undone.Error != "" {
		t.Fatalf("executing the undo: %s", undone.Error)
	}
	if strings.Contains(members(t, sreDN), linusDN) {
		t.Errorf("Linus is still in SRE after the undo")
	}
}
