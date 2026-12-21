package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/safetext"
)

// A community plugin is code Marmot does not trust, so what its runs write is held to what it owns. Everything here runs on the server, where a run's entities are written, so it holds whether the plugin ran in the scheduler, in the CLI or in a runner.

// CommunityApprovals tells the run service what an administrator approved a community plugin for. Without one, the runs of every community plugin are refused.
type CommunityApprovals interface {
	// ApprovedPermissions returns the permissions approved for the plugin, or an error when it is not approved or is disabled.
	ApprovedPermissions(ctx context.Context, pluginID string) (pluginsdk.Permissions, error)
}

// ErrCommunityNotAllowed is returned, wrapped, for a community plugin's run the server does not accept as a whole.
var ErrCommunityNotAllowed = errors.New("community plugin not allowed")

// SetCommunityApprovals sets where the approvals of community plugins are read from.
func (s *service) SetCommunityApprovals(approvals CommunityApprovals) {
	s.communityApprovals = approvals
}

// communityRun is what the server holds a community plugin's run to: its ID, the pipeline the run belongs to and the permissions an administrator approved.
type communityRun struct {
	source      string
	pipeline    string
	permissions pluginsdk.Permissions
}

// communityPolicy returns the policy for a run of a community plugin, or nil for any other run. The source the run was started for decides, and a batch that names another source is refused, so a push cannot pass a community plugin's entities off as a core plugin's.
func (s *service) communityPolicy(ctx context.Context, run *plugin.Run, pipelineName, sourceName string) (*communityRun, error) {
	if !plugin.IsCommunityID(run.SourceName) && !plugin.IsCommunityID(sourceName) {
		return nil, nil
	}
	if run.SourceName != sourceName || run.PipelineName != pipelineName {
		return nil, fmt.Errorf("%w: %w: the run was started for pipeline %s and plugin %s, not pipeline %s and plugin %s", ErrInvalidInput, ErrCommunityNotAllowed, run.PipelineName, run.SourceName, pipelineName, sourceName)
	}
	if s.communityApprovals == nil {
		return nil, fmt.Errorf("%w: %w: community plugins are not enabled on this server, so plugin %s may not write to the catalog", ErrInvalidInput, ErrCommunityNotAllowed, sourceName)
	}
	permissions, err := s.communityApprovals.ApprovedPermissions(ctx, sourceName)
	if err != nil {
		return nil, fmt.Errorf("%w: %w: plugin %s: %w", ErrInvalidInput, ErrCommunityNotAllowed, sourceName, err)
	}
	return &communityRun{source: sourceName, pipeline: pipelineName, permissions: permissions}, nil
}

// requireCapability refuses a section of a run the plugin was not approved for, as a whole.
func (c *communityRun) requireCapability(capability pluginsdk.Capability, count int) error {
	if count == 0 || c.permissions.HasCapability(capability) {
		return nil
	}
	return fmt.Errorf("%w: %w: plugin %s sent %s, which it was not approved for, so the batch was refused as a whole. Its author declares the %s capability in marmot-plugin.yaml, and an administrator approves the new version", ErrInvalidInput, ErrCommunityNotAllowed, c.source, strings.ReplaceAll(string(capability), "_", " "), capability)
}

// ownership is what the contributions to one asset say about a community plugin's claim on it.
type ownership struct {
	// foreign names another system that describes the asset as its owner or federator, empty when there is none.
	foreign string
	// mine is set when this plugin's own pipeline contributes to the asset.
	mine bool
	// sameSource is set when any pipeline of this plugin contributes to it.
	sameSource bool
}

// claimingRoles are the roles that say a writer speaks for an asset rather than mentioning it or editing it by hand.
var claimingRoles = map[string]bool{asset.RoleNative: true, asset.RoleFederated: true, asset.RoleCommunity: true}

// ownershipOf reads who speaks for an asset.
func (s *service) ownershipOf(ctx context.Context, c *communityRun, assetID string) (ownership, error) {
	var o ownership
	contributions, err := s.assetService.Contributions(ctx, assetID)
	if err != nil {
		return o, err
	}
	for _, contribution := range contributions {
		info := asset.ParseWriter(contribution.Writer)
		isSource := info.Kind == "pipeline" && info.Source == c.source
		if isSource {
			o.sameSource = true
			if info.Pipeline == c.pipeline {
				o.mine = true
			}
			continue
		}
		if claimingRoles[contribution.Role] && o.foreign == "" {
			o.foreign = describeWriter(info, contribution.Writer)
		}
	}
	return o, nil
}

// describeWriter names a writer in a message.
func describeWriter(info asset.WriterInfo, writer string) string {
	if info.Kind == "pipeline" {
		return fmt.Sprintf("plugin %s (pipeline %s)", info.Source, info.Pipeline)
	}
	return writer
}

// foreignAssetError says why a community plugin may not change an asset.
func (c *communityRun) foreignAssetError(foreign string) string {
	return fmt.Sprintf("this asset is described by %s, so community plugin %s may not change it", foreign, c.source)
}

// ownsMRN reports whether this plugin's pipeline contributes to the asset at an MRN, which is what makes the asset its own to attach lineage, documentation, statistics and run history to.
func (s *service) ownsMRN(ctx context.Context, c *communityRun, cache map[string]bool, ref string) bool {
	if owned, ok := cache[ref]; ok {
		return owned
	}
	owned := false
	if found, err := s.assetService.GetByMRNs(ctx, []string{ref}); err == nil {
		if a := found[ref]; a != nil {
			if o, err := s.ownershipOf(ctx, c, a.ID); err == nil {
				owned = o.mine && o.foreign == ""
			}
		}
	}
	cache[ref] = owned
	return owned
}

// claimable reports whether a community plugin may move an asset to a new MRN: only an asset its own pipelines made, and no other system speaks for.
func (s *service) claimable(ctx context.Context, c *communityRun, a *asset.Asset) bool {
	o, err := s.ownershipOf(ctx, c, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Could not read who describes an asset; not moving it")
		return false
	}
	return o.sameSource && o.foreign == ""
}

// cleanCommunityInputs drops the characters a reader cannot see from everything a community plugin's run sends, and line breaks from values that belong on one line. The plugin's host does the same, and doing it here as well holds it for every way a run reaches the server.
func cleanCommunityInputs(assets []CreateAssetInput, lineage []LineageInput, docs []DocumentationInput, stats []StatisticInput, terms []GlossaryTermInput) {
	line := func(p *string) {
		if p != nil {
			*p = safetext.Line(*p)
		}
	}
	text := func(p *string) {
		if p != nil {
			*p = safetext.Clean(*p)
		}
	}
	lines := func(values []string) {
		for i := range values {
			values[i] = safetext.Line(values[i])
		}
	}
	for i := range assets {
		a := &assets[i]
		line(&a.Name)
		line(a.MRN)
		line(&a.Type)
		text(a.Description)
		text(a.Query)
		line(a.QueryLanguage)
		lines(a.Providers)
		lines(a.Tags)
		lines(a.Terms)
		lines(a.PreviousMRNs)
		a.Metadata = cleanAnyMap(a.Metadata)
		a.Schema = cleanAnyMap(a.Schema)
		for _, link := range a.ExternalLinks {
			for k, v := range link {
				delete(link, k)
				link[safetext.Line(k)] = safetext.Line(v)
			}
		}
		// A community plugin speaks for itself alone, so it cannot record what other sources said about an asset.
		a.Sources = nil
	}
	for i := range lineage {
		line(&lineage[i].Source)
		line(&lineage[i].Target)
		line(&lineage[i].Type)
		line(&lineage[i].JobMRN)
	}
	for i := range docs {
		line(&docs[i].AssetMRN)
		line(&docs[i].Type)
		text(&docs[i].Content)
	}
	for i := range stats {
		line(&stats[i].AssetMRN)
		line(&stats[i].MetricName)
	}
	for i := range terms {
		t := &terms[i]
		line(&t.Name)
		line(&t.Parent)
		text(&t.Definition)
		text(&t.Description)
		lines(t.Synonyms)
		lines(t.Tags)
		lines(t.RelatedTerms)
		lines(t.AssetMRNs)
		t.Metadata = cleanAnyMap(t.Metadata)
	}
}

// cleanAnyMap cleans the keys and string values of a map, nested maps and lists included, to a fixed depth.
func cleanAnyMap(m map[string]interface{}) map[string]interface{} {
	return cleanMapDepth(m, 0)
}

const maxCleanDepth = 32

func cleanMapDepth(m map[string]interface{}, depth int) map[string]interface{} {
	if m == nil {
		return nil
	}
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[safetext.Line(k)] = cleanAny(v, depth+1)
	}
	return out
}

func cleanAny(v interface{}, depth int) interface{} {
	if depth > maxCleanDepth {
		return nil
	}
	switch t := v.(type) {
	case string:
		return safetext.Clean(t)
	case map[string]interface{}:
		return cleanMapDepth(t, depth)
	case []interface{}:
		out := make([]interface{}, len(t))
		for i := range t {
			out[i] = cleanAny(t[i], depth+1)
		}
		return out
	}
	return v
}

// communityRefusal returns why a community plugin's run may not change an asset, or "" when it may: it may change an asset no other system speaks for.
func (s *service) communityRefusal(ctx context.Context, c *communityRun, assetID string) string {
	o, err := s.ownershipOf(ctx, c, assetID)
	if err != nil {
		return fmt.Sprintf("could not read who describes this asset: %v", err)
	}
	if o.foreign != "" {
		return c.foreignAssetError(o.foreign)
	}
	return ""
}

// ownedStatistics keeps the statistics for assets the plugin's own pipeline describes and warns about the rest.
func (s *service) ownedStatistics(ctx context.Context, c *communityRun, owned map[string]bool, stats []StatisticInput, response *ProcessAssetsResponse) []StatisticInput {
	kept := stats[:0:0]
	refused := 0
	for _, stat := range stats {
		ref := stat.AssetMRN
		if resolved, err := s.assetService.ResolveMRN(ctx, ref); err == nil && resolved != "" {
			ref = resolved
		}
		if !s.ownsMRN(ctx, c, owned, ref) {
			refused++
			continue
		}
		kept = append(kept, stat)
	}
	if refused > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("%d statistics were left out because community plugin %s may only record statistics for assets its own pipeline describes", refused, c.source))
	}
	return kept
}
