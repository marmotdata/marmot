package dbtcloud

import (
	"os"
	"path/filepath"
	"testing"
)

// loadTestdata reads a directory's manifest.json and catalog.json, as plugins/dbt's loadArtifacts does with include_catalog on, into an artifactSource with cfg.
func loadTestdata(t *testing.T, dir string, cfg *artifactConfig) *artifactSource {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, c, r, err := parseArtifacts(manifest, catalog, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &artifactSource{config: cfg, manifest: m, catalog: c, runResults: r}
}
