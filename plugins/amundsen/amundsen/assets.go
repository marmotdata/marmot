package amundsen

import (
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// sourceName is what Amundsen-sourced properties are recorded under on
// an asset. It stays distinct from the provider so that an asset
// discovered by both this plugin and the technology's native plugin
// shows both contributions.
const sourceName = "Amundsen"

// Statistics Amundsen can supply. Amundsen counts how often a table or
// dashboard was read rather than how large it is, so these are not the
// asset.row_count family the database plugins emit.
const (
	metricReadCount     = "asset.read_count"
	metricUniqueReaders = "asset.unique_readers"
)

// collector accumulates everything one discovery run produces, and
// remembers the MRN behind every Amundsen key so the lineage passes can
// resolve their endpoints.
type collector struct {
	config     *Config
	now        time.Time
	assets     []pluginsdk.Asset
	lineage    []pluginsdk.LineageEdge
	statistics []pluginsdk.Statistic

	// mrnByKey resolves an Amundsen node key to the MRN of the asset it
	// produced. Amundsen's lineage relationships reference nodes by key.
	mrnByKey map[string]string
	// ownersByTable holds the owners read before the tables, keyed by
	// Amundsen table key.
	ownersByTable map[string][]owner
	// seenMRN keeps two Amundsen entries that project onto one MRN from
	// becoming two assets, and seenEdge does the same for lineage,
	// holding each edge's position in lineage.
	seenMRN  map[string]struct{}
	seenEdge map[string]int
}

func newCollector(config *Config) *collector {
	return &collector{
		config:        config,
		now:           time.Now(),
		mrnByKey:      make(map[string]string),
		ownersByTable: make(map[string][]owner),
		seenMRN:       make(map[string]struct{}),
		seenEdge:      make(map[string]int),
	}
}

// newAsset builds the parts every Amundsen entry shares: identity,
// description, tags, the Amundsen source record and any links the run
// was configured with.
//
// The MRN has to match what the technology's own plugin produces, or the two runs stop merging onto one asset. provider is used unslugged for the same reason, so a provider with a space, such as "Delta Lake", lands that space in the MRN, which is where the technology's own plugin lands too.
func (c *collector) newAsset(assetType, provider string, id identity, description string, tags []string, metadata map[string]any) pluginsdk.Asset {
	name := id.Name
	mrnValue := assetMRN(assetType, provider, id.Path...)

	if metadata == nil {
		metadata = make(map[string]any)
	}

	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Schema:    make(map[string]string),
		Tags:      append(tags, pluginsdk.InterpolateTags(c.config.Tags, metadata)...),
		Sources: []pluginsdk.AssetSource{{
			Name:       sourceName,
			LastSyncAt: c.now,
			Properties: metadata,
			Priority:   1,
		}},
	}

	asset.PreviousMRNs = previousMRNs(assetType, provider, id, mrnValue)

	if c.config.IncludeDescriptions && description != "" {
		asset.Description = &description
	}

	for _, link := range c.config.ExternalLinks {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: link.Name, Icon: link.Icon, URL: link.URL})
	}

	return asset
}

// add records an asset and the Amundsen key it came from, so the lineage
// passes can find it.
//
// Two Amundsen entries can land on one MRN when the technology's plugin does not use a level Amundsen has, such as the cluster of a MySQL table. Keeping the first and reporting the rest is the same outcome the native plugin reaches.
func (c *collector) add(key string, asset pluginsdk.Asset) bool {
	if _, seen := c.seenMRN[*asset.MRN]; seen {
		log.Debug().Str("mrn", *asset.MRN).Str("key", key).Msg("Skipping an Amundsen entry that projects onto an MRN already discovered")
		return false
	}
	c.seenMRN[*asset.MRN] = struct{}{}

	c.assets = append(c.assets, asset)
	if key != "" {
		c.mrnByKey[key] = *asset.MRN
	}
	return true
}

// link records a lineage edge, skipping one already recorded. Amundsen
// stores its table lineage twice, once as HAS_UPSTREAM and once as
// HAS_DOWNSTREAM, so duplicates are normal rather than a mistake. It
// returns the recorded edge, which stays valid until the next link.
func (c *collector) link(source, target, edgeType string) *pluginsdk.LineageEdge {
	if source == "" || target == "" || source == target {
		return nil
	}

	key := source + "|" + target + "|" + edgeType
	if position, seen := c.seenEdge[key]; seen {
		return &c.lineage[position]
	}
	c.seenEdge[key] = len(c.lineage)

	c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	return &c.lineage[len(c.lineage)-1]
}

// stat records one usage metric, leaving out the zero that Amundsen
// reports for anything nobody has read.
func (c *collector) stat(assetMRN, metric string, value float64) {
	if !c.config.IncludeUsage || value <= 0 {
		return
	}
	c.statistics = append(c.statistics, pluginsdk.Statistic{AssetMRN: assetMRN, MetricName: metric, Value: value})
}

// assetMRN is the single place an Amundsen MRN is built. Every pass goes through it, including the lineage ones, so they can never drift into addressing the same table differently. Amundsen holds no address for the systems it describes, so every MRN has no zone.
func assetMRN(assetType, provider string, path ...string) string {
	return mrn.Asset(assetType, provider, path...).String()
}

// previousMRNs lists the MRNs earlier releases gave an asset when they differ from the current one: the single-string legacy name, and, for a technology whose provider has since changed, the same MRN and legacy name under the earlier provider. The server moves an asset found under one of them to the new MRN, keeping its id and everything attached to it.
func previousMRNs(assetType, provider string, id identity, current string) []string {
	candidates := []string{mrn.New(assetType, provider, id.Legacy)}
	if id.EarlierProvider != "" && id.EarlierProvider != provider {
		candidates = append(candidates, assetMRN(assetType, id.EarlierProvider, id.Path...), mrn.New(assetType, id.EarlierProvider, id.Legacy))
	}
	var previous []string
	for _, m := range candidates {
		if m != current && !slices.Contains(previous, m) {
			previous = append(previous, m)
		}
	}
	return previous
}

// identity is what names one asset: its own name, the levels its MRN is built from and the single string earlier releases built the MRN from.
type identity struct {
	Name   string
	Path   []string
	Legacy string
	// EarlierProvider is the provider earlier releases filed the asset under, when it has since changed to match the technology's own plugin.
	EarlierProvider string
}

// flatIdent names an asset by one level.
func flatIdent(name string) identity {
	return identity{Name: name, Path: []string{name}, Legacy: name}
}

// putIf writes a metadata key only when the value carries information,
// keeping empty strings and empty lists out of the catalog.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case int64:
		if v == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}
