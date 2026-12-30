// Package marquez imports a Marquez metadata store into Marmot: its namespaces, the datasets and jobs it recorded from OpenLineage events, and the lineage between them, column by column where a dataset carries a columnLineage facet. Datasets and jobs get the MRNs Marmot's own OpenLineage endpoint gives the same namespace and name, so moving producers from Marquez to Marmot never duplicates an asset. It also offers read-only tools for a job's recent runs and a dataset's version history, and a trigger that reports failed runs.
package marquez

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Marquez"
	namespaceType = "Namespace"

	defaultPageSize = 100
	maxPageSize     = 1000
)

// Lineage edge types. An input feeds the job that reads it and the job produces its outputs; a column mapping sits on a direct edge from the input dataset to the output dataset.
const (
	edgeFeeds     = "FEEDS"
	edgeProduces  = "PRODUCES"
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"
)

// Config for the Marquez plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL   string `json:"url" label:"Marquez URL" description:"Address of the Marquez API, such as http://marquez.example.com:5000." validate:"required,url"`
	Token string `json:"token,omitempty" group:"Authentication" label:"Bearer token" description:"Token sent as a bearer token, for a Marquez behind a proxy that asks for one. Marquez itself has no authentication." sensitive:"true"`

	Namespaces           []string `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"Only import these Marquez namespaces. Leave empty for every namespace."`
	IncludeJobs          bool     `json:"include_jobs" group:"Discovery" label:"Jobs" description:"Import jobs, with lineage from the datasets they read to the datasets they write." default:"true"`
	IncludeColumnLineage bool     `json:"include_column_lineage" group:"Discovery" label:"Column lineage" description:"Turn each dataset's columnLineage facet into column lineage between datasets." default:"true"`

	PageSize int `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing namespaces, datasets and jobs." default:"100" validate:"omitempty,min=1,max=1000"`
}

// Example configuration for the plugin
var _ = `
url: "http://marquez.example.com:5000"
namespaces:
  - "orders-etl"
  - "postgres://orders-db.example.com:5432"
tags:
  - "marquez"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "marquez",
		MarmotVersion: ">=0.13.0",
		// Datasets belong to the systems that hold them: their own plugins' descriptions, schemas and metadata win.
		Federates:   true,
		Name:        "Marquez",
		Description: "Import the namespaces, datasets, jobs and lineage a Marquez server recorded from OpenLineage events",
		Icon:        "marquez",
		Category:    "lineage",
		Status:      "experimental",
		Features:    []string{"Assets", "Lineage"},
		ConfigSpec:  pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Marquez namespace metadata fields"),
			pluginsdk.AssetSchemaOf(DatasetFields{}, "Dataset", "Metadata on a dataset imported from Marquez"),
			pluginsdk.AssetSchemaOf(JobFields{}, "Job", "Metadata on a job imported from Marquez"),
		},
	}
}

// Source implements the Marquez plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	u, err := url.Parse(config.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("url must be an http or https address")
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	return config, nil
}

func newClientFor(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), config.URL, config.Token)
}

// Validate validates the plugin configuration without calling Marquez.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	assets map[string]bool
	edges  map[string]int
	// datasets maps a dataset's namespace and name to its MRN.
	datasets map[datasetKey]string
}

// Discover imports the namespaces, datasets and jobs Marquez holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newClientFor(ctx, config)
	d := &discovery{
		config:   config,
		result:   &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		assets:   map[string]bool{},
		edges:    map[string]int{},
		datasets: map[datasetKey]string{},
	}

	all, err := c.listNamespaces(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Marquez namespaces: %w", err)
	}
	for _, want := range config.Namespaces {
		if !slices.ContainsFunc(all, func(ns namespace) bool { return ns.Name == want }) {
			log.Warn().Str("namespace", want).Msg("Configured namespace is not in Marquez")
		}
	}
	var namespaces []namespace
	for _, ns := range all {
		if ns.IsHidden || (len(config.Namespaces) > 0 && !slices.Contains(config.Namespaces, ns.Name)) {
			continue
		}
		namespaces = append(namespaces, ns)
	}
	sort.Slice(namespaces, func(i, j int) bool { return namespaces[i].Name < namespaces[j].Name })

	var datasets []dataset
	var jobs []job
	for _, ns := range namespaces {
		list, err := c.listDatasets(ctx, ns.Name, config.PageSize)
		if err != nil {
			return nil, fmt.Errorf("listing the datasets of Marquez namespace %s: %w", addressName(ns.Name), err)
		}
		datasets = append(datasets, list...)
		if config.IncludeJobs {
			list, err := c.listJobs(ctx, ns.Name, config.PageSize)
			if err != nil {
				return nil, fmt.Errorf("listing the jobs of Marquez namespace %s: %w", addressName(ns.Name), err)
			}
			jobs = append(jobs, list...)
		}
	}
	namespaces, datasets, jobs = storedNamespaces(namespaces, datasets, jobs)
	sort.SliceStable(datasets, func(i, j int) bool {
		return datasets[i].Namespace+"\x00"+datasets[i].Name < datasets[j].Namespace+"\x00"+datasets[j].Name
	})
	sort.SliceStable(jobs, func(i, j int) bool {
		return jobs[i].Namespace+"\x00"+jobs[i].Name < jobs[j].Namespace+"\x00"+jobs[j].Name
	})

	nsMRNs := map[string]string{}
	for _, ns := range namespaces {
		nsMRNs[ns.Name] = d.addNamespace(ns)
	}
	for _, ds := range datasets {
		if ds.Deleted {
			continue
		}
		d.addDataset(ds)
	}
	jobMRNs := d.addJobs(jobs, nsMRNs)
	if config.IncludeColumnLineage {
		d.addColumnLineage(datasets, jobs, jobMRNs)
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Marquez discovery completed")
	return d.result, nil
}

// storedNamespaces names each namespace without the user or secret it may hold, as a producer can send a connection string for one. What is in a namespace that can't be read is left out.
func storedNamespaces(namespaces []namespace, datasets []dataset, jobs []job) ([]namespace, []dataset, []job) {
	namespaces = readable(namespaces, func(ns *namespace) *string { return &ns.Name })
	datasets = readable(datasets, func(ds *dataset) *string { return &ds.Namespace })
	jobs = readable(jobs, func(j *job) *string { return &j.Namespace })
	for i := range jobs {
		jobs[i].Inputs = readable(jobs[i].Inputs, func(n *nodeID) *string { return &n.Namespace })
		jobs[i].Outputs = readable(jobs[i].Outputs, func(n *nodeID) *string { return &n.Namespace })
	}
	return namespaces, datasets, jobs
}

// readable cleans the namespace of each item and keeps the items it can be read of.
func readable[T any](items []T, namespace func(*T) *string) []T {
	kept := items[:0]
	for _, item := range items {
		name := namespace(&item)
		stored := addressName(*name)
		if stored == "" && *name != "" {
			log.Warn().Msg("Leaving out part of a Marquez namespace whose name cannot be read")
			continue
		}
		*name = stored
		kept = append(kept, item)
	}
	return kept
}

// datasetMRN is the MRN of a dataset by namespace and name: the one imported in this run, or the one its namespace and name give.
func (d *discovery) datasetMRN(ns, name string) string {
	if m, ok := d.datasets[datasetKey{ns, name}]; ok {
		return m
	}
	m := identifyDataset(&Dataset{Namespace: ns, Name: name}, "").MRN
	if d.config.Zone != "" {
		m = withZone(m, d.config.Zone)
	}
	return m
}

func (d *discovery) addNamespace(ns namespace) string {
	m := mrn.Asset(namespaceType, provider, ns.Name).WithZone(d.config.Zone).String()
	name := ns.Name
	metadata := map[string]any{"namespace": ns.Name}
	setString(metadata, "owner_name", ns.OwnerName)
	a := pluginsdk.Asset{MRN: &m, Name: &name, Type: namespaceType, Providers: []string{provider}, Metadata: metadata, Tags: d.tags(nil)}
	if ns.Description != nil && *ns.Description != "" {
		a.Description = ns.Description
	}
	d.add(a)
	return m
}

func (d *discovery) addDataset(ds dataset) {
	a, key := datasetAsset(ds, d.config.Zone)
	a.Tags = d.tags(a.Tags)
	d.datasets[key] = *a.MRN
	d.add(a)
}

// addJobs adds each job and its lineage, and returns each job's MRN by namespace and Marquez name.
func (d *discovery) addJobs(jobs []job, nsMRNs map[string]string) map[datasetKey]string {
	byName := map[datasetKey]*job{}
	for i := range jobs {
		byName[datasetKey{jobs[i].Namespace, jobs[i].Name}] = &jobs[i]
	}
	// A parent job Marquez knows only from its children's parent facets has no facets of its own; it is the DAG of an Airflow task, as the OpenLineage endpoint files it.
	airflowParents := map[datasetKey]bool{}
	for _, j := range jobs {
		if j.ParentJobName != nil && jobEvent(j, nil).integration() == "AIRFLOW" {
			airflowParents[datasetKey{j.Namespace, *j.ParentJobName}] = true
		}
	}

	mrns := map[datasetKey]string{}
	for _, j := range jobs {
		key := datasetKey{j.Namespace, j.Name}
		a := jobAsset(j, airflowParents[key], d.config.Zone)
		a.Tags = d.tags(a.Tags)
		d.add(a)
		mrns[key] = *a.MRN
	}
	for _, j := range jobs {
		jm := mrns[datasetKey{j.Namespace, j.Name}]
		d.link(nsMRNs[j.Namespace], jm, edgeContains, nil)
		if j.ParentJobName != nil {
			if parent, ok := mrns[datasetKey{j.Namespace, *j.ParentJobName}]; ok && byName[datasetKey{j.Namespace, *j.ParentJobName}] != nil {
				d.link(parent, jm, edgeContains, nil)
			}
		}
		for _, in := range j.Inputs {
			d.link(d.datasetMRN(in.Namespace, in.Name), jm, edgeFeeds, nil)
		}
		for _, out := range j.Outputs {
			d.link(jm, d.datasetMRN(out.Namespace, out.Name), edgeProduces, nil)
		}
	}
	return mrns
}

// addColumnLineage adds a direct edge from each input dataset to each output dataset whose columnLineage facet maps columns from it, naming the job that writes the output when exactly one does.
func (d *discovery) addColumnLineage(datasets []dataset, jobs []job, jobMRNs map[datasetKey]string) {
	writers := map[datasetKey][]string{}
	for _, j := range jobs {
		for _, out := range j.Outputs {
			k := datasetKey{out.Namespace, out.Name}
			writers[k] = append(writers[k], jobMRNs[datasetKey{j.Namespace, j.Name}])
		}
	}
	for _, ds := range datasets {
		if ds.Deleted {
			continue
		}
		out := &Dataset{Namespace: ds.Namespace, Name: ds.Name, Facets: ds.Facets}
		bySource := columnMappings(out)
		if len(bySource) == 0 {
			continue
		}
		target := d.datasetMRN(ds.Namespace, ds.Name)
		jobMRN := ""
		if w := writers[datasetKey{ds.Namespace, ds.Name}]; len(w) == 1 {
			jobMRN = w[0]
		}
		keys := make([]datasetKey, 0, len(bySource))
		for k := range bySource {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			return keys[i].namespace+"\x00"+keys[i].name < keys[j].namespace+"\x00"+keys[j].name
		})
		for _, k := range keys {
			source := d.datasetMRN(k.namespace, k.name)
			if source == target {
				// A statement that reads and writes one table maps its columns onto themselves; there is no edge to draw.
				continue
			}
			d.link(source, target, edgeDependsOn, &pluginsdk.LineageEdge{JobMRN: jobMRN, ColumnLineage: bySource[k].edges()})
		}
	}
}

// add records an asset once; Marquez can list the same dataset twice across pages that shifted.
func (d *discovery) add(a pluginsdk.Asset) {
	if d.assets[*a.MRN] {
		return
	}
	d.assets[*a.MRN] = true
	d.result.Assets = append(d.result.Assets, a)
}

// link records an edge once. A second column mapping for the same pair is merged into the first.
func (d *discovery) link(source, target, edgeType string, extra *pluginsdk.LineageEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if i, ok := d.edges[key]; ok {
		if extra != nil {
			d.result.Lineage[i].ColumnLineage = append(d.result.Lineage[i].ColumnLineage, extra.ColumnLineage...)
		}
		return
	}
	d.edges[key] = len(d.result.Lineage)
	edge := pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType}
	if extra != nil {
		edge.JobMRN = extra.JobMRN
		edge.ColumnLineage = extra.ColumnLineage
	}
	d.result.Lineage = append(d.result.Lineage, edge)
}

func (d *discovery) tags(own []string) []string {
	return dedupe(append(append([]string{}, own...), d.config.Tags...))
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func dedupe(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
