// Package markdown catalogues a folder of Markdown files as Marmot
// knowledge entries: policies, decisions, runbooks, incidents and the
// other kinds, each linked to the assets its frontmatter names. The folder
// can be local, in S3 or Git through filesource, or a SilverBullet space
// read over its HTTP file API.
package markdown

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
)

// Backend names, as they appear in metadata.
const (
	backendLocal        = "local"
	backendS3           = "s3"
	backendGit          = "git"
	backendSilverBullet = "silverbullet"
)

// Providers. A SilverBullet space is its own provider so knowledge rules
// and searches can tell its pages from files in a repository.
const (
	providerMarkdown     = "Markdown"
	providerSilverBullet = "SilverBullet"
)

const (
	defaultMaxFileBytes = 1 << 20
	maxFileBytesCeiling = 16 << 20
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID: "markdown",
		// Knowledge entries arrived after 0.14.0; on an older Marmot these
		// assets would be plain assets of an unfamiliar type.
		MarmotVersion: ">=0.15.0",
		Name:          "Markdown",
		Description:   "Catalogue Markdown files from a folder, a Git repository, S3 or SilverBullet as knowledge entries",
		Icon:          "markdown",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Knowledge", "Documentation"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(EntryFields{}, "Knowledge entry",
				"A policy, decision, runbook, incident, guide, reference, fact, brand voice, writing style or design system read from one Markdown file"),
		},
		// The collection, named after the repository, bucket, folder or
		// host, is already part of every MRN, so two people syncing the same
		// handbook should land on the same entries rather than one set per
		// machine, as file scope would give them.
		IdentityScope: pluginsdk.IdentityScopeAccount,
	}
}

// Source is the plugin's Source and Toolset.
type Source struct{}

// Config for the Markdown plugin.
type Config struct {
	pluginsdk.BaseConfig         `json:",inline"`
	*filesource.FileSourceConfig `json:",inline"`

	Path         string              `json:"path,omitempty" description:"Folder or file to read: a local path, s3://bucket/prefix or git::https://host/repo.git//docs?ref=main. Leave empty to read SilverBullet"`
	SilverBullet *SilverBulletConfig `json:"silverbullet,omitempty" label:"SilverBullet" description:"Read the pages of a SilverBullet space over its HTTP file API instead of a folder"`
	Collection   string              `json:"collection,omitempty" description:"Keeps these entries' MRNs apart from another folder's with the same paths. Defaults to the repository, bucket, folder or SilverBullet host name"`

	Include                   []string   `json:"include,omitempty" group:"Discovery" description:"Glob patterns of files to read, relative to the folder. * stays within a folder and ** crosses folders" default:"[\"**/*.md\"]"`
	Exclude                   []string   `json:"exclude,omitempty" group:"Discovery" description:"Glob patterns of files to skip, checked after include"`
	KindMapping               []KindRule `json:"kind_mapping,omitempty" group:"Discovery" description:"The kind of a file whose frontmatter names none, by path. The first rule that matches wins"`
	DefaultKind               string     `json:"default_kind,omitempty" group:"Discovery" description:"The kind of a file that neither its frontmatter nor kind_mapping gives one. Empty skips such files"`
	IncludeWithoutFrontmatter bool       `json:"include_without_frontmatter" group:"Discovery" description:"Read files with no YAML frontmatter too, taking their kind from kind_mapping or default_kind" default:"false"`

	MaxFileBytes int    `json:"max_file_bytes,omitempty" group:"Advanced" description:"Largest file read, in bytes. Larger files are skipped" default:"1048576"`
	LinkBaseURL  string `json:"link_base_url,omitempty" group:"Advanced" label:"Link base URL" description:"Where people read the files, with each file's path appended, such as https://github.com/acme/handbook/blob/main/docs. Worked out for GitHub repositories and SilverBullet"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what propose_edit may change. Tools run only in a runner that allows them"`
}

// KindRule maps the files under a path to a kind.
type KindRule struct {
	Pattern string `json:"pattern" description:"Glob pattern, such as runbooks/** or adr/*.md" validate:"required"`
	Kind    string `json:"kind" description:"policy, decision, runbook, incident, guide, reference, fact, brand-voice, writing-style or design-system" validate:"required"`
}

// SilverBulletConfig points the plugin at a SilverBullet space.
type SilverBulletConfig struct {
	URL       string `json:"url" label:"URL" description:"The space's address, such as https://notes.example.com"`
	Token     string `json:"token,omitempty" description:"API token from SilverBullet's dashboard. Defaults to $SILVERBULLET_TOKEN" sensitive:"true"`
	Folder    string `json:"folder,omitempty" description:"Only read pages under this folder of the space, such as Knowledge"`
	AllowHTTP bool   `json:"allow_http,omitempty" label:"Allow HTTP" description:"Allow a plain http URL to a host other than this machine, such as a service inside a cluster. The token then crosses that network unencrypted"`
}

// Example configuration for the plugin
var _ = `
path: "git::https://github.com/acme/handbook.git//docs?ref=main"
kind_mapping:
  - pattern: "runbooks/**"
    kind: "runbook"
  - pattern: "adr/**"
    kind: "decision"
tags:
  - "handbook"
`

func envToken() string { return os.Getenv(tokenEnv) }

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
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) validate() error {
	hasSB := c.SilverBullet != nil && c.SilverBullet.URL != ""
	switch {
	case hasSB && c.Path != "":
		return fmt.Errorf("set either path or silverbullet.url, not both")
	case !hasSB && c.Path == "":
		return fmt.Errorf("set path to a folder, s3:// prefix or git:: repository, or silverbullet.url")
	}
	if hasSB {
		if _, err := parseSilverBulletURL(c.SilverBullet.URL, c.SilverBullet.AllowHTTP); err != nil {
			return err
		}
		if f := strings.Trim(c.SilverBullet.Folder, "/"); f != "" {
			if err := checkRelPath(f); err != nil || hiddenPath(f) {
				return fmt.Errorf("silverbullet.folder %q must be a plain folder of the space", c.SilverBullet.Folder)
			}
		}
	}
	if _, err := compileGlobs(c.Include); err != nil {
		return fmt.Errorf("include: %w", err)
	}
	if _, err := compileGlobs(c.Exclude); err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	for i, r := range c.KindMapping {
		if _, err := compileGlob(r.Pattern); err != nil {
			return fmt.Errorf("kind_mapping[%d]: %w", i, err)
		}
		if _, ok := kindOf(r.Kind); !ok {
			return fmt.Errorf("kind_mapping[%d]: %q is not a kind; use one of %s", i, r.Kind, strings.Join(kindIDs(), ", "))
		}
	}
	if c.DefaultKind != "" {
		if _, ok := kindOf(c.DefaultKind); !ok {
			return fmt.Errorf("default_kind %q is not a kind; use one of %s", c.DefaultKind, strings.Join(kindIDs(), ", "))
		}
	}
	if c.MaxFileBytes < 0 || c.MaxFileBytes > maxFileBytesCeiling {
		return fmt.Errorf("max_file_bytes must be between 1 and %d", maxFileBytesCeiling)
	}
	if c.LinkBaseURL != "" {
		u, err := url.Parse(c.LinkBaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("link_base_url %q must be an http or https URL", c.LinkBaseURL)
		}
	}
	return c.Tools.validate()
}

func (c *Config) maxFileBytes() int64 {
	if c.MaxFileBytes == 0 {
		return defaultMaxFileBytes
	}
	return int64(c.MaxFileBytes)
}

// sourceType is which backend the config names.
func (c *Config) sourceType() string {
	if c.SilverBullet != nil && c.SilverBullet.URL != "" {
		return backendSilverBullet
	}
	if c.FileSourceConfig != nil && c.SourceType != "" {
		return c.SourceType
	}
	return filesource.DetectSourceType(c.Path)
}

func (c *Config) provider() string {
	if c.sourceType() == backendSilverBullet {
		return providerSilverBullet
	}
	return providerMarkdown
}

// collection names the folder in every MRN. A configured one wins;
// otherwise it comes from where the files live, so two repositories that
// both hold docs/runbooks/restart.md stay apart.
func (c *Config) collection() string {
	if c.Collection != "" {
		return c.Collection
	}
	// A single file, such as AGENTS.md, names its collection without the
	// extension, which an MRN would otherwise have to quote.
	name := c.defaultCollection()
	for _, ext := range []string{".md", ".markdown"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

func (c *Config) defaultCollection() string {
	switch c.sourceType() {
	case backendSilverBullet:
		u, err := url.Parse(c.SilverBullet.URL)
		if err == nil {
			return u.Hostname()
		}
	case backendGit:
		repoURL, sub, _ := c.gitParts()
		name := strings.TrimSuffix(path.Base(strings.TrimRight(repoURL, "/")), ".git")
		if sub != "" {
			return name + "/" + strings.Trim(sub, "/")
		}
		return name
	case backendS3:
		bucket, key, err := filesource.ParseS3Path(c.Path)
		if err == nil {
			return strings.Trim(bucket+"/"+key, "/")
		}
	}
	return filepath.Base(filepath.Clean(c.Path))
}

// gitParts returns the repository URL, the path inside it and the ref,
// from git_source when set and the git:: path otherwise, as filesource
// resolves them.
func (c *Config) gitParts() (repoURL, sub, ref string) {
	if c.FileSourceConfig != nil && c.GitSource != nil {
		gs := c.GitSource
		repoURL, sub, ref = gs.URL, gs.Path, gs.Ref
	}
	if strings.HasPrefix(c.Path, "git::") {
		u, s, r := filesource.ParseGitPath(c.Path)
		if repoURL == "" {
			repoURL = u
		}
		if sub == "" {
			sub = s
		}
		if ref == "" {
			ref = r
		}
	}
	if ref == "" {
		ref = "main"
	}
	return repoURL, strings.Trim(sub, "/"), ref
}

// gitHubBlobBase is where a file in a GitHub repository is shown, or "" for
// any other host, whose URL layout the plugin does not guess.
func gitHubBlobBase(repoURL, ref string) string {
	u, err := url.Parse(repoURL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") {
		return ""
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if strings.Count(repo, "/") != 1 {
		return ""
	}
	return "https://github.com/" + repo + "/blob/" + url.PathEscape(ref)
}

// openBackend connects to wherever the config's files live.
func openBackend(ctx context.Context, c *Config) (backend, error) {
	if c.sourceType() == backendSilverBullet {
		return newSilverBullet(c.SilverBullet)
	}
	local, cleanup, err := filesource.ResolveFilePath(ctx, c.FileSourceConfig, c.Path)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", c.Path, err)
	}
	b := &dirBackend{kind: c.sourceType(), root: local, cleanup: cleanup}
	info, err := os.Stat(local)
	if err != nil {
		b.close()
		return nil, fmt.Errorf("reading %s: %w", c.Path, err)
	}
	if !info.IsDir() {
		b.root, b.single = filepath.Dir(local), filepath.Base(local)
	}
	if b.kind == backendGit {
		repoURL, sub, ref := c.gitParts()
		b.repoPrefix = sub
		if base := gitHubBlobBase(repoURL, ref); base != "" {
			b.linkBase = base
			if sub != "" {
				b.linkBase = joinURL(base, sub)
			}
			if b.single != "" {
				// The file's own name is appended by link, so the base is
				// its folder.
				b.linkBase = strings.TrimSuffix(b.linkBase, "/"+escapeSegment(b.single))
			}
		}
	}
	if c.LinkBaseURL != "" {
		b.linkBase = c.LinkBaseURL
	}
	return b, nil
}

// Validate checks a config without reading any files.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if config.sourceType() == backendLocal {
		if _, err := os.Stat(config.Path); err != nil {
			return nil, fmt.Errorf("path %s: %w", config.Path, err)
		}
	}
	return raw, nil
}

// Discover reads every file the config selects and returns one knowledge
// entry per file that has a kind.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	b, err := openBackend(ctx, config)
	if err != nil {
		return nil, err
	}
	defer b.close()

	entries, err := discoverEntries(ctx, config, b)
	if err != nil {
		return nil, err
	}
	result := &pluginsdk.DiscoveryResult{}
	for _, e := range entries {
		result.Assets = append(result.Assets, e.asset)
		if e.writeup != "" {
			result.Documentation = append(result.Documentation, pluginsdk.Documentation{
				MRN: *e.asset.MRN, Content: e.writeup, Source: config.provider(),
			})
		}
	}
	return result, nil
}

// selector decides which listed files are read at all, for discovery and
// for the tools alike, so a tool can never read a file discovery would
// have skipped.
type selector struct {
	include []glob
	exclude []glob
}

func newSelector(c *Config) (*selector, error) {
	patterns := c.Include
	if len(patterns) == 0 {
		patterns = []string{"**/*.md"}
	}
	include, err := compileGlobs(patterns)
	if err != nil {
		return nil, err
	}
	exclude, err := compileGlobs(c.Exclude)
	if err != nil {
		return nil, err
	}
	return &selector{include: include, exclude: exclude}, nil
}

// why returns "" for a file to read, or why it is skipped.
func (s *selector) why(p string) string {
	switch {
	case checkRelPath(p) != nil:
		return "not a plain path"
	case hiddenPath(p):
		return "in a hidden folder"
	case isSecretFile(p):
		return "named like a file that holds credentials"
	case !anyMatch(s.include, p):
		return "not matched by include"
	case anyMatch(s.exclude, p):
		return "matched by exclude"
	}
	return ""
}

func uniqueStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
