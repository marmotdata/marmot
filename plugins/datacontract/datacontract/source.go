// Package datacontract imports Open Data Contract Standard (ODCS) v3 contracts and Open Data Product Standard (ODPS) v1 data products from files. Each contract becomes a DataContract asset, and what it says about its datasets, such as descriptions, owners, tags, service levels and quality rules, is written onto the asset the dataset's own plugin catalogs, under the MRN that plugin gives it. The files can be local, in S3 or Git through filesource, or at an HTTP URL.
package datacontract

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/rs/zerolog/log"
)

const (
	defaultMaxFileBytes = 4 << 20
	maxFileBytesCeiling = 64 << 20
)

var defaultInclude = []string{"**/*.yaml", "**/*.yml", "**/*.json"}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "datacontract",
		MarmotVersion: ">=0.15.0",
		Name:          "Data contract",
		Description:   "Import Open Data Contract Standard contracts and Open Data Product Standard data products from files, and add them to the datasets Marmot already catalogs",
		Icon:          "datacontract",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		// A contract describes datasets other plugins own, so what it says ranks below what those plugins say.
		Federates:  true,
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ContractFields{}, contractType, "One per Open Data Contract Standard contract"),
			pluginsdk.AssetSchemaOf(ProductFields{}, productType, "One per Open Data Product Standard data product"),
			pluginsdk.AssetSchemaOf(DatasetFields{}, "Dataset", "Added to each table, view or topic a contract governs, on the asset its own plugin catalogs"),
		},
	}
}

// Source is the plugin's Source.
type Source struct{}

// Config for the data contract plugin.
type Config struct {
	*filesource.FileSourceConfig `json:",inline"`

	Path string `json:"path" description:"Contract file or folder to read: a local path, an http or https URL, s3://bucket/prefix or git::https://host/repo.git//contracts?ref=main"`

	Include          []string          `json:"include,omitempty" group:"Discovery" description:"Glob patterns of files to read in a folder, relative to it. * stays within a folder and ** crosses folders. Files that are not a data contract or data product are skipped" default:"[\"**/*.yaml\", \"**/*.yml\", \"**/*.json\"]"`
	Exclude          []string          `json:"exclude,omitempty" group:"Discovery" description:"Glob patterns of files to skip, checked after include"`
	AttachToDatasets bool              `json:"attach_to_datasets" group:"Discovery" description:"Add each contract's descriptions, owners, tags, service levels and quality rules to the datasets it governs, on the asset their own plugin catalogs. A dataset no pipeline has cataloged yet is skipped and gets them once its plugin runs. Off, only the contract and data product assets and their lineage are written" default:"true"`
	ServerZones      map[string]string `json:"server_zones,omitempty" group:"Advanced" label:"Server zones" description:"Marmot zone of each contract server's system, as the server's name in the contract to a zone. Without one, the server's host is sent for Marmot to resolve"`
	Environments     []string          `json:"environments,omitempty" group:"Discovery" description:"Only link contracts to datasets on servers in these environments, such as prod. Empty uses every server"`
	LinkBase         string            `json:"link_base,omitempty" group:"Discovery" description:"Web address of the folder path points at, such as a repository's browse URL. Each file's path within the folder is added to it to link the contract to its source"`
	Lenient          bool              `json:"lenient" group:"Discovery" description:"Skip a file that does not match its standard's schema and log it, instead of failing the run" default:"false"`

	MaxFileBytes int `json:"max_file_bytes,omitempty" group:"Advanced" description:"Largest file read, in bytes. A larger file fails the run" default:"4194304"`
}

// Example configuration for the plugin
var _ = `
path: "git::https://github.com/acme/data-contracts.git//contracts?ref=main"
link_base: "https://github.com/acme/data-contracts/blob/main/contracts"
environments:
  - prod
server_zones:
  production: prod-eu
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
	config.applyDefaults(raw)
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) applyDefaults(raw pluginsdk.RawConfig) {
	c.Path = strings.TrimSpace(c.Path)
	c.LinkBase = strings.TrimSpace(c.LinkBase)
	if len(c.Include) == 0 {
		c.Include = append([]string(nil), defaultInclude...)
	}
	if _, set := raw["attach_to_datasets"]; !set {
		c.AttachToDatasets = true
	}
	if c.MaxFileBytes == 0 {
		c.MaxFileBytes = defaultMaxFileBytes
	}
}

func (c *Config) validate() error {
	if c.Path == "" {
		return fmt.Errorf("set path to a contract file, a folder, an http or https URL, an s3:// prefix or a git:: repository")
	}
	if isURL(c.Path) {
		u, err := url.Parse(c.Path)
		if err != nil || u.Host == "" {
			return fmt.Errorf("path %q is not a valid URL", c.Path)
		}
	}
	if c.LinkBase != "" {
		u, err := url.Parse(c.LinkBase)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("link_base %q is not an http or https URL", c.LinkBase)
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
	for name, zone := range c.ServerZones {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(zone) == "" {
			return fmt.Errorf("server_zones needs a server name and a zone in every entry")
		}
	}
	return nil
}

// wantsEnvironment reports whether datasets on a server in env are linked.
func (c *Config) wantsEnvironment(env string) bool {
	if len(c.Environments) == 0 {
		return true
	}
	for _, e := range c.Environments {
		if strings.EqualFold(strings.TrimSpace(e), strings.TrimSpace(env)) {
			return true
		}
	}
	return false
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

// Discover reads every file the config selects and returns the contracts, data products and dataset additions in them. A file that does not match its standard's schema fails the run with its name and line, unless lenient is set; a file that is neither a contract nor a product is skipped. A run that finds no contract or product at all fails, so a wrong path never withdraws everything an earlier run wrote.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	files, err := readFiles(ctx, config)
	if err != nil {
		return nil, err
	}
	c := newCollector(config)
	for _, f := range files {
		err := c.addFile(f)
		switch {
		case err == nil:
		case errors.Is(err, errNotADocument):
			log.Debug().Str("file", f.name).Msg("Skipping a file that is not a data contract or data product")
		case config.Lenient:
			log.Warn().Err(err).Msg("Skipping a file that could not be read")
		default:
			return nil, err
		}
	}
	if c.read == 0 {
		return nil, fmt.Errorf("no data contract or data product found in %s", config.Path)
	}
	log.Debug().Int("files", len(files)).Int("documents", c.read).Int("assets", len(c.assets)).Msg("Read data contract files")
	return &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage}, nil
}
