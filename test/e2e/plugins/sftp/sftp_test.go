//go:build e2e

// Package sftp seeds an atmoz/sftp server with the checked-in tree in fixture/data, runs the sftp plugin through Marmot as a pipeline run and checks the folders, files, columns and CONTAINS edges that land against expected.json, then that a second run changes nothing and that deleting a file removes its asset.
package sftp

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-sftp")

var fx = harness.NewFixture("sftp")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// tarTree packs fixture/data, replacing any file named in overrides, with fixed modes and owners so the plugin sees the same attributes on every machine.
func tarTree(t *testing.T, overrides map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	root := fx.Path("fixture/data")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: 0o755, Uid: 1001, Gid: 100, ModTime: time.Now()})
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if o, ok := overrides[rel]; ok {
			b = o
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: 0o644, Size: int64(len(b)), Uid: 1001, Gid: 100, ModTime: time.Now()}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	if err != nil {
		t.Fatalf("packing the fixture: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func size(t *testing.T, rel string) string {
	t.Helper()
	info, err := os.Stat(fx.Path(filepath.Join("fixture/data", rel)))
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(info.Size(), 10)
}

func TestSFTP(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	overrides := map[string][]byte{}
	if harness.Breaking() {
		overrides["sales/orders.csv"] = fx.File(t, "fixture/break-orders.csv")
	}
	fx.Exec(t, "sftp", tarTree(t, overrides), "sh", "-c", "rm -rf /home/e2e/data/* && tar -x -f - -C /home/e2e/data && chown -R 1001:100 /home/e2e/data")

	port := fx.Port(t, "sftp", 22)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{
		"ZONE": zone, "PORT": port,
		"SIZE_ORDERS": size(t, "sales/orders.csv"), "SIZE_OLD": size(t, "sales/archive/old.json"), "SIZE_README": size(t, "readme.txt"),
	})
	portNum, _ := strconv.Atoi(port)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-sftp"), "sftp", map[string]any{
		"host": "127.0.0.1", "port": portNum, "username": "e2e", "password": "e2e",
		"root_directories": []string{"/data"}, "zone": zone, "tags": []string{"e2e"},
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
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the file at the root; only its asset goes, because no catalogued folder holds it.
	fx.Exec(t, "sftp", nil, "rm", "/home/e2e/data/readme.txt")
	gone := fmt.Sprintf("mrn://asset/file/sftp@%s/readme.txt", zone)
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a file deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
