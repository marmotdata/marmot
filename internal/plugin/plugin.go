package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"sigs.k8s.io/yaml"
)

// TagsConfig, Filter, and ExternalLink are wire types shared with plugins.
// Marmot host code uses them as aliases of the SDK types so plugin authors
// and marmot always agree on the shape.
type TagsConfig = pluginsdk.TagsConfig
type Filter = pluginsdk.Filter
type ExternalLink = pluginsdk.ExternalLink

type Config struct {
	Name string      `json:"name" yaml:"name"`
	Runs []SourceRun `json:"runs" yaml:"runs"`
	// Allow is what the pipeline's owner allows its community plugins: the private endpoints and local paths their settings name. marmot ingest saves it as the pipeline's allowances.
	Allow *Allow `json:"allow,omitempty" yaml:"allow,omitempty"`
}

// Allow lists private, local or loopback endpoints (host:port, or unix: and a socket path) and local paths that a pipeline's owner allows its community plugins.
type Allow struct {
	Hosts []string `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	Paths []string `json:"paths,omitempty" yaml:"paths,omitempty"`
}

// SourceRun maps source names to their raw configurations
type SourceRun map[string]RawPluginConfig

// RawPluginConfig holds the raw JSON configuration for a plugin
// It uses a `map[string]interface{}` to unmarshal arbitrary JSON data
// for each plugin's specific config.
type RawPluginConfig map[string]interface{} // @name RawPluginConfig

// BaseConfig mirrors pluginsdk.BaseConfig; kept as a type alias so host
// code can embed it in configs without importing the SDK package name.
type BaseConfig = pluginsdk.BaseConfig

// PluginConfig combines base config with plugin-specific fields
type PluginConfig struct {
	BaseConfig `json:",inline"`
	Source     string `json:"source,omitempty"`
}

// DiscoveryResult contains all discovered assets, lineage, and documentation
type DiscoveryResult struct {
	Assets        []asset.Asset             `json:"assets"`
	Lineage       []lineage.LineageEdge     `json:"lineage"`
	Documentation []assetdocs.Documentation `json:"documentation"`
	Statistics    []Statistic               `json:"statistics"`
	RunHistory    []AssetRunHistory         `json:"run_history,omitempty"`
	GlossaryTerms []GlossaryTerm            `json:"glossary_terms,omitempty"`
	// ZoneBindings are the hosts the plugin connected to and the zone each belongs to.
	ZoneBindings []asset.ZoneBinding `json:"zone_bindings,omitempty"`
	// NotRead are the parts of the source this run could not read; what earlier runs sent of them is kept.
	NotRead []NotRead `json:"not_read,omitempty"`
	// ReachedAt are the addresses the plugin reached the source at.
	ReachedAt []pluginsdk.Identifier `json:"reached_at,omitempty"`
}

// FeatureNotRead is the feature a plugin lists when it names in DiscoveryResult.NotRead every part of the source it could not read, so what is missing from its result is really gone.
const FeatureNotRead = "Unread Parts"

// SaysNotRead reports whether a plugin names what it could not read, instead of leaving it out.
func SaysNotRead(meta pluginsdk.Meta) bool {
	return slices.ContainsFunc(meta.Features, func(f string) bool { return strings.EqualFold(strings.TrimSpace(f), FeatureNotRead) })
}

// NotRead mirrors pluginsdk.NotRead: a part of the source named by the asset it sits under, by asset type or by both, and the reason a person reads.
type NotRead struct {
	Under  string `json:"under,omitempty"`
	Type   string `json:"type,omitempty"`
	Reason string `json:"reason"`
} // @name NotRead

// GlossaryTerm mirrors pluginsdk.GlossaryTerm: a business definition the
// source system curates. A term is identified by Name, which the plugin
// makes unique and stable, so Parent refers to another term's Name.
type GlossaryTerm struct {
	Name        string                 `json:"name"`
	Definition  string                 `json:"definition"`
	Description string                 `json:"description,omitempty"`
	Parent      string                 `json:"parent,omitempty"`
	Synonyms    []string               `json:"synonyms,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	// RelatedTerms names terms that sit beside this one.
	RelatedTerms []string `json:"related_terms,omitempty"`
	// AssetMRNs are assets the term describes; only assets the catalog already holds are linked.
	AssetMRNs []string `json:"asset_mrns,omitempty"`
}

// AssetRunHistory contains run history events for an asset
type AssetRunHistory struct {
	AssetMRN string            `json:"asset_mrn"`
	Runs     []RunHistoryEvent `json:"runs"`
}

// RunHistoryEvent represents a single run event (START, COMPLETE, FAIL, etc.)
type RunHistoryEvent struct {
	RunID        string                 `json:"run_id"`
	JobNamespace string                 `json:"job_namespace"`
	JobName      string                 `json:"job_name"`
	EventType    string                 `json:"event_type"` // START, RUNNING, COMPLETE, FAIL, ABORT
	EventTime    time.Time              `json:"event_time"`
	RunFacets    map[string]interface{} `json:"run_facets,omitempty"`
	JobFacets    map[string]interface{} `json:"job_facets,omitempty"`
}

type Statistic struct {
	AssetMRN   string  `json:"asset_mrn"`
	MetricName string  `json:"metric_name"`
	Value      float64 `json:"value"`
}

// Run represents a single run
type Run struct {
	ID           string          `json:"id"`
	PipelineName string          `json:"pipeline_name"`
	SourceName   string          `json:"source_name"`
	RunID        string          `json:"run_id"`
	Status       RunStatus       `json:"status"`
	StartedAt    time.Time       `json:"started_at"`
	CompletedAt  *time.Time      `json:"completed_at,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
	Config       RawPluginConfig `json:"config,omitempty"`
	Summary      *RunSummary     `json:"summary,omitempty"`
	CreatedBy    string          `json:"created_by"`
	// Owner is who started the run: the schedule for a scheduled run, the principal for a CLI or API run. Checkpoints and the run's contributions to assets belong to the pipeline, source and owner together, so two people running the same pipeline file never treat each other's assets as stale.
	Owner string `json:"owner,omitempty"`
	// KeepsNotRead is set on a run just started through the API: this server keeps the parts a batch says it could not read. A server that predates them leaves it out, and would remove those parts instead.
	KeepsNotRead bool `json:"keeps_not_read,omitempty"`
} // @name PluginRun

type RunStatus string // @name RunStatus

const (
	StatusRunning   RunStatus = "running"
	StatusCompleted RunStatus = "completed"
	StatusFailed    RunStatus = "failed"
	StatusCancelled RunStatus = "cancelled"
)

// RunSummary contains summary statistics for a run
type RunSummary struct {
	AssetsCreated      int `json:"assets_created"`
	AssetsUpdated      int `json:"assets_updated"`
	AssetsDeleted      int `json:"assets_deleted"`
	LineageCreated     int `json:"lineage_created"`
	LineageUpdated     int `json:"lineage_updated"`
	DocumentationAdded int `json:"documentation_added"`
	ErrorsCount        int `json:"errors_count"`
	TotalEntities      int `json:"total_entities"`
	DurationSeconds    int `json:"duration_seconds"`
	// Glossary counts are absent from runs that predate them, and from
	// sources that curate no business terms.
	GlossaryTermsCreated int `json:"glossary_terms_created,omitempty"`
	GlossaryTermsUpdated int `json:"glossary_terms_updated,omitempty"`
	GlossaryTermsRemoved int `json:"glossary_terms_removed,omitempty"`
	AssetsTermsLinked    int `json:"assets_terms_linked,omitempty"`
	// LineageDeleted counts the edges a destroy run removed; it is absent from runs that removed none and from runs that predate it.
	LineageDeleted int `json:"lineage_deleted,omitempty"`
	// Warnings are what a person should know of a run that succeeded, one line each, such as a part of the source it could not read.
	Warnings []string `json:"warnings,omitempty"`
	// FoundNothing is true when the first of the warnings says that the run found nothing, or nothing in what it found.
	FoundNothing bool           `json:"found_nothing,omitempty"`
	Missing      *MissingAssets `json:"missing,omitempty"`
} // @name RunSummary

// MissingAssets are the assets a run kept because it found nothing where there was something, which a login that lost a right sees as well. Only a person can say that they are gone.
type MissingAssets struct {
	// Count is how many assets were kept, and Types how many of each type.
	Count int           `json:"count"`
	Types []MissingType `json:"types"`
	// NoneOf are the types the run found nothing of, with how many of each were kept.
	NoneOf []MissingType `json:"none_of,omitempty"`
	// Inside are the first of the containers the run found empty, and InsideCount is how many there were.
	Inside      []MissingInside `json:"inside,omitempty"`
	InsideCount int             `json:"inside_count,omitempty"`
	// Nothing is true when the run found no asset at all, and Others is how many links, documents and glossary terms were kept with nothing found.
	Nothing bool `json:"nothing,omitempty"`
	Others  int  `json:"others,omitempty"`
	// Reasons are what the plugin itself said of why it found none of a type.
	Reasons []string `json:"reasons,omitempty"`
	// Warnings are those of the run's warnings that tell this.
	Warnings []string `json:"warnings,omitempty"`
	// Removing is true while they are being removed. Removed is how many went so far, and StillDescribed how many stay because another pipeline or person describes them as well.
	Removing       bool `json:"removing,omitempty"`
	Removed        int  `json:"removed,omitempty"`
	StillDescribed int  `json:"still_described,omitempty"`
	// PutAway is how many went with something that people had written on them, which comes back with the asset.
	PutAway int `json:"put_away,omitempty"`
	// RemovedBy is who had them removed, RemovingAt the last sign of that work and RemovedAt when it was done.
	RemovedBy  string     `json:"removed_by,omitempty"`
	RemovingAt *time.Time `json:"removing_at,omitempty"`
	RemovedAt  *time.Time `json:"removed_at,omitempty"`
} // @name MissingAssets

// removingFor is how long after its last sign a removal counts as going on. Its server may have stopped.
const removingFor = time.Minute

// UnmarshalJSON also works out whether the removal is going on.
func (m *MissingAssets) UnmarshalJSON(data []byte) error {
	type stored MissingAssets
	if err := json.Unmarshal(data, (*stored)(m)); err != nil {
		return err
	}
	m.Removing = m.RemovedAt == nil && m.RemovingAt != nil && time.Since(*m.RemovingAt) < removingFor
	return nil
}

// MissingInside is a container a run found empty.
type MissingInside struct {
	MRN  string `json:"mrn"`
	Name string `json:"name"`
	Type string `json:"type"`
} // @name MissingInside

// MissingType is a type of asset and how many of it a run kept.
type MissingType struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
} // @name MissingType

// RunCheckpoint tracks what entities were processed in a run
type RunCheckpoint struct {
	ID           string    `json:"id"`
	RunID        string    `json:"run_id"`
	EntityType   string    `json:"entity_type"` // 'asset', 'lineage', 'documentation'
	EntityMRN    string    `json:"entity_mrn"`
	Operation    string    `json:"operation"`     // 'created', 'updated', 'deleted', 'skipped'
	SourceFields []string  `json:"source_fields"` // Which fields this source contributed
	CreatedAt    time.Time `json:"created_at"`
}

type Source interface {
	Validate(config RawPluginConfig) (RawPluginConfig, error)
	Discover(ctx context.Context, config RawPluginConfig) (*DiscoveryResult, error)
}

// UnmarshalPluginConfig unmarshals raw config into a specific plugin config type
func UnmarshalPluginConfig[T any](raw RawPluginConfig) (*T, error) {
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("re-marshaling config: %w", err)
	}

	var config T
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("unmarshaling into plugin config: %w", err)
	}

	return &config, nil
}
