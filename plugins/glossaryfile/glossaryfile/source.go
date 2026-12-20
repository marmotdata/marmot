// Package glossaryfile imports a business glossary from files: CSV, in the column sets OpenMetadata and DataHub
// export or a plain documented one, and SKOS vocabularies in Turtle. The files can be local, in S3 or Git through
// filesource, or at an HTTP URL.
package glossaryfile

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/rs/zerolog/log"
)

// Formats a file can be read as.
const (
	formatAuto = "auto"
	formatCSV  = "csv"
	formatSKOS = "skos"
)

const (
	defaultMaxFileBytes = 16 << 20
	maxFileBytesCeiling = 128 << 20
	defaultLanguage     = "en"
	defaultListSep      = ";"
)

var defaultInclude = []string{"**/*.csv", "**/*.tsv", "**/*.ttl", "**/*.nt"}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "glossaryfile",
		MarmotVersion: ">=0.15.0",
		Name:          "Glossary file",
		Description:   "Import a business glossary from CSV or SKOS files, such as a glossary exported from another catalog",
		Icon:          "glossaryfile",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Glossary"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
	}
}

// Source is the plugin's Source.
type Source struct{}

// Config for the glossary file plugin.
type Config struct {
	*filesource.FileSourceConfig `json:",inline"`

	Path     string `json:"path" description:"Glossary file or folder to read: a local path, an http or https URL, s3://bucket/prefix or git::https://host/repo.git//glossary?ref=main"`
	Glossary string `json:"glossary,omitempty" description:"A term to place every top-level term under. An OpenMetadata export takes it from its parent column, or from this setting or the file name when no row has a parent"`

	Include       []string      `json:"include,omitempty" group:"Discovery" description:"Glob patterns of files to read in a folder, relative to it. * stays within a folder and ** crosses folders" default:"[\"**/*.csv\", \"**/*.tsv\", \"**/*.ttl\", \"**/*.nt\"]"`
	Exclude       []string      `json:"exclude,omitempty" group:"Discovery" description:"Glob patterns of files to skip, checked after include"`
	Format        string        `json:"format,omitempty" group:"Discovery" description:"How to read the files: csv, skos (Turtle or N-Triples) or auto, which goes by each file's extension" validate:"omitempty,oneof=auto csv skos" default:"auto"`
	Columns       *ColumnConfig `json:"columns,omitempty" group:"Discovery" description:"Header names of a CSV whose columns differ from the documented set, such as one exported from another catalog. Setting any of them reads every CSV with these names"`
	ListSeparator string        `json:"list_separator,omitempty" group:"Discovery" description:"What separates the values in a CSV cell that holds a list, such as synonyms or owners. OpenMetadata and DataHub exports use their own" default:";"`
	Language      string        `json:"language,omitempty" group:"Discovery" description:"The language of the SKOS labels and definitions to import, as a language tag. Labels without a language are used when none match" default:"en"`
	Lenient       bool          `json:"lenient" group:"Discovery" description:"Skip a malformed CSV row or SKOS concept and log it, instead of failing the run. A Turtle syntax error always fails the run" default:"false"`

	MaxFileBytes int `json:"max_file_bytes,omitempty" group:"Advanced" description:"Largest file read, in bytes. A larger file fails the run" default:"16777216"`
}

// ColumnConfig names the CSV headers that hold each part of a term.
type ColumnConfig struct {
	Name         string `json:"name,omitempty" description:"Header of the term's name, which identifies it"`
	Definition   string `json:"definition,omitempty" description:"Header of the term's definition"`
	Description  string `json:"description,omitempty" description:"Header of a longer description, kept apart from the definition"`
	Parent       string `json:"parent,omitempty" description:"Header of the name of the term this one sits under"`
	Synonyms     string `json:"synonyms,omitempty" description:"Header of the term's synonyms"`
	RelatedTerms string `json:"related_terms,omitempty" description:"Header of the names of related terms"`
	Tags         string `json:"tags,omitempty" description:"Header of the term's tags"`
	Owners       string `json:"owners,omitempty" description:"Header of the term's owners"`
	Assets       string `json:"assets,omitempty" description:"Header of the assets the term applies to, by MRN or qualified name"`
}

// Example configuration for the plugin
var _ = `
path: "git::https://github.com/acme/data-governance.git//glossary?ref=main"
include:
  - "**/*.csv"
  - "vocabularies/*.ttl"
glossary: "Business glossary"
`

// loadConfig unmarshals, defaults and validates a raw config.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, raw)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.applyDefaults()
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) applyDefaults() {
	c.Path = strings.TrimSpace(c.Path)
	c.Glossary = strings.TrimSpace(c.Glossary)
	if len(c.Include) == 0 {
		c.Include = append([]string(nil), defaultInclude...)
	}
	if c.Format == "" {
		c.Format = formatAuto
	}
	if c.ListSeparator == "" {
		c.ListSeparator = defaultListSep
	}
	if c.Language == "" {
		c.Language = defaultLanguage
	}
	if c.MaxFileBytes == 0 {
		c.MaxFileBytes = defaultMaxFileBytes
	}
}

func (c *Config) validate() error {
	if c.Path == "" {
		return fmt.Errorf("set path to a glossary file, a folder, an http or https URL, an s3:// prefix or a git:: repository")
	}
	if isURL(c.Path) {
		u, err := url.Parse(c.Path)
		if err != nil || u.Host == "" {
			return fmt.Errorf("path %q is not a valid URL", c.Path)
		}
	}
	for _, p := range append(append([]string(nil), c.Include...), c.Exclude...) {
		if !doublestar.ValidatePattern(p) {
			return fmt.Errorf("%q is not a valid glob pattern", p)
		}
	}
	if c.MaxFileBytes < 0 || c.MaxFileBytes > maxFileBytesCeiling {
		return fmt.Errorf("max_file_bytes must be between 1 and %d", maxFileBytesCeiling)
	}
	if strings.ContainsAny(c.ListSeparator, "\"\r\n") {
		return fmt.Errorf("list_separator cannot hold a quote or a line break")
	}
	if c.Columns != nil && c.Columns.any() && strings.TrimSpace(c.Columns.Name) == "" {
		return fmt.Errorf("columns.name is required when any column is renamed")
	}
	return nil
}

func (cc *ColumnConfig) any() bool {
	if cc == nil {
		return false
	}
	return cc.Name != "" || cc.Definition != "" || cc.Description != "" || cc.Parent != "" || cc.Synonyms != "" ||
		cc.RelatedTerms != "" || cc.Tags != "" || cc.Owners != "" || cc.Assets != ""
}

// sourceType is which backend the config names.
func (c *Config) sourceType() string {
	if isURL(c.Path) {
		return "url"
	}
	if c.FileSourceConfig != nil && c.SourceType != "" {
		return c.SourceType
	}
	return filesource.DetectSourceType(c.Path)
}

func isURL(p string) bool {
	lower := strings.ToLower(p)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// Validate checks a config without reading any files.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if config.sourceType() == "local" {
		if _, err := os.Stat(config.Path); err != nil {
			return nil, fmt.Errorf("path %s: %w", config.Path, err)
		}
	}
	return raw, nil
}

// Discover reads every glossary file the config selects and returns their terms. Any file that cannot be read or
// parsed fails the run, so a run never sends part of a glossary.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	files, err := readFiles(ctx, config)
	if err != nil {
		return nil, err
	}
	g := newGlossary(config)
	for _, f := range files {
		if err := g.addFile(f); err != nil {
			return nil, err
		}
	}
	terms, err := g.terms()
	if err != nil {
		return nil, err
	}
	log.Debug().Int("files", len(files)).Int("terms", len(terms)).Msg("Read glossary files")
	return &pluginsdk.DiscoveryResult{GlossaryTerms: terms}, nil
}
