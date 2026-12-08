package mysql

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TestParseConfigBoolDefaults checks the documented true defaults apply when their keys are absent and an explicit false is kept.
func TestParseConfigBoolDefaults(t *testing.T) {
	base := func() pluginsdk.RawConfig {
		return pluginsdk.RawConfig{"host": "localhost", "user": "marmot", "database": "shop"}
	}

	cfg, err := parseConfig(base())
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if !cfg.IncludeColumns || !cfg.IncludeRowCounts || !cfg.DiscoverForeignKeys {
		t.Errorf("defaults: include_columns=%v include_row_counts=%v discover_foreign_keys=%v, want all true", cfg.IncludeColumns, cfg.IncludeRowCounts, cfg.DiscoverForeignKeys)
	}

	raw := base()
	raw["include_columns"] = false
	raw["include_row_counts"] = false
	raw["discover_foreign_keys"] = false
	cfg, err = parseConfig(raw)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.IncludeColumns || cfg.IncludeRowCounts || cfg.DiscoverForeignKeys {
		t.Errorf("explicit false: include_columns=%v include_row_counts=%v discover_foreign_keys=%v, want all false", cfg.IncludeColumns, cfg.IncludeRowCounts, cfg.DiscoverForeignKeys)
	}
}
