//go:build e2e

// Package markdown runs the markdown plugin through Marmot over a copy of the checked-in handbook in fixture/handbook and checks the knowledge entries that land against expected.json, then that a second run changes nothing and that deleting one file removes its entry.
package markdown

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-markdown")

var fx = harness.NewFixture("markdown")

// workDir makes a directory this run owns under the stack's files directory, the one path stack.sh lists in plugins.allowed_file_paths, because Marmot refuses plugin file settings outside it.
func workDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(harness.EnvPath()), "files")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("%s the stack has no files directory for plugins to read (%v)", harness.InfraPrefix, err)
	}
	dir, err := os.MkdirTemp(root, "markdown-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatalf("copying the handbook: %v", err)
	}
}

// revision is the plugin's source_revision of a file: sha256 of its bytes as read.
func revision(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestMarkdown(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)

	dir := workDir(t)
	copyTree(t, fx.Path("fixture/handbook"), dir)
	if harness.Breaking() {
		if err := os.WriteFile(filepath.Join(dir, "adr", "0001-use-postgres.md"), fx.File(t, "fixture/break-adr.md"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{
		"ZONE":        zone,
		"REV_RUNBOOK": revision(t, filepath.Join(dir, "runbooks", "restart-kafka.md")),
		"REV_ADR":     revision(t, fx.Path("fixture/handbook/adr/0001-use-postgres.md")),
		"REV_GUIDE":   revision(t, filepath.Join(dir, "guides", "On call.md")),
	})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-markdown"), "markdown", map[string]any{
		"path":          dir,
		"collection":    "handbook",
		"zone":          zone,
		"tags":          []string{"e2e"},
		"link_base_url": "https://docs.example.test/handbook",
		"kind_mapping":  []map[string]string{{"pattern": "adr/**", "kind": "decision"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.HideFile(dir))

	// Removal: delete the ADR; its decision entry goes.
	if err := os.Remove(filepath.Join(dir, "adr", "0001-use-postgres.md")); err != nil {
		t.Fatal(err)
	}
	gone := "mrn://asset/decision/markdown@" + zone + "/handbook.adr.0001-use-postgres"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a file deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
