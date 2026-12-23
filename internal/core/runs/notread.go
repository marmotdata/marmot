package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// containsEdge is the lineage type that says one asset holds another.
const containsEdge = "contains"

// maxNotReadReason bounds the sentence a plugin gives for a part it could not read.
const maxNotReadReason = 500

// maxNotReadLines bounds the warnings one run gets for its unread parts.
const maxNotReadLines = 20

// NotReadInput is a part of the source a run could not read: the asset it sits under, an asset type or both, which means the assets of that type under that asset.
type NotReadInput struct {
	Under  string `json:"under,omitempty"`
	Type   string `json:"type,omitempty"`
	Reason string `json:"reason"`
}

// keptParts is what a run keeps from its baseline because it could not read it. A nil keptParts keeps nothing.
type keptParts struct {
	// assets are the baseline assets of the unread parts that this run did not send, by the MRN they have today.
	assets map[string]bool
	// under are the assets the unread parts are named by, whose links and documents are kept even when the run sent the asset itself.
	under map[string]bool
	// moved are the assets the run found inside another asset than before, so the link from where they were is not kept.
	moved map[string]bool
	// resolved gives the MRN today for each one the baseline's links and documents name.
	resolved map[string]string
}

// checkNotRead cleans the parts a run could not read and refuses ones that name nothing to keep. A run that read nothing at all is a failure, not an unread part.
func checkNotRead(parts []NotReadInput, sent int) ([]NotReadInput, error) {
	if len(parts) == 0 {
		return nil, nil
	}
	out := make([]NotReadInput, len(parts))
	for i, p := range parts {
		p = NotReadInput{Under: safetext.Line(p.Under), Type: safetext.Line(p.Type), Reason: safetext.Truncate(safetext.Line(p.Reason), maxNotReadReason)}
		if p.Reason == "" {
			return nil, fmt.Errorf("%w: a part that was not read needs a reason", ErrInvalidInput)
		}
		if p.Under == "" && p.Type == "" {
			return nil, fmt.Errorf("%w: a part that was not read needs the asset it is under or an asset type: %s", ErrInvalidInput, p.Reason)
		}
		if p.Under != "" {
			under, err := asset.CanonicalMRN(p.Under)
			if err != nil {
				return nil, fmt.Errorf("%w: a part that was not read is under %q, which is not an MRN", ErrInvalidInput, p.Under)
			}
			p.Under = under
		}
		out[i] = p
	}
	if sent == 0 {
		return nil, fmt.Errorf("%w: nothing could be read: %s", ErrInvalidInput, out[0].Reason)
	}
	return out, nil
}

// planKept works out which of the baseline's assets the unread parts cover and adds a warning for each part to the response. What sits inside an asset is known from the CONTAINS links earlier runs of this pipeline sent, so nothing another pipeline said is kept or needed here.
func (s *service) planKept(ctx context.Context, parts []NotReadInput, baseline, assetBaseline map[string]*plugin.RunCheckpoint, lineage []LineageInput, response *ProcessAssetsResponse) (*keptParts, error) {
	if len(parts) == 0 {
		return nil, nil
	}
	k := &keptParts{assets: map[string]bool{}, under: map[string]bool{}, moved: map[string]bool{}}

	sent := map[string]bool{}
	for _, a := range response.Assets {
		// An asset the run found but could not write has not been read into the catalog, so it can still be kept.
		if a.MRN != "" && a.Status != StatusFailed {
			sent[a.MRN] = true
		}
	}

	links, err := s.baselineLinks(ctx, baseline, lineage, k)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	children, parents := map[string][]string{}, map[string]map[string]bool{}
	for _, l := range links.before {
		known[l.source], known[l.target] = true, true
		if l.kind == containsEdge {
			children[l.source] = append(children[l.source], l.target)
			if parents[l.target] == nil {
				parents[l.target] = map[string]bool{}
			}
			parents[l.target][l.source] = true
		}
	}
	for _, l := range links.now {
		// Shared storage is inside every machine, so only a holder it did not have before says that an asset moved.
		if l.kind == containsEdge && sent[l.target] && len(parents[l.target]) > 0 && !parents[l.target][l.source] {
			k.moved[l.target] = true
		}
	}

	var unsent []string
	for m, cp := range assetBaseline {
		known[m] = true
		if cp.Operation != StatusDeleted && !sent[m] {
			unsent = append(unsent, m)
		}
	}
	slices.Sort(unsent)
	stored, err := s.assetService.GetByMRNs(ctx, unsent)
	if err != nil {
		return nil, fmt.Errorf("reading the assets of unread parts: %w", err)
	}

	// below lists everything inside the given assets, themselves included. It looks past an asset the run sent, but not past one that moved to a part it did read.
	below := func(roots []string) []string {
		seen := map[string]bool{}
		var out []string
		for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
			if m := queue[0]; !seen[m] {
				seen[m] = true
				out = append(out, m)
				for _, child := range children[m] {
					if !k.moved[child] {
						queue = append(queue, child)
					}
				}
			}
		}
		return out
	}
	ofType := func(mrns []string, assetType string) []string {
		return slices.DeleteFunc(slices.Clone(mrns), func(m string) bool { return stored[m] == nil || !strings.EqualFold(stored[m].Type, assetType) })
	}

	// Parts with the same reason read as one line.
	var reasons []string
	keptFor := map[string]map[string]bool{}
	for _, part := range parts {
		covered := unsent
		if part.Under != "" {
			under, err := s.knownParent(ctx, part.Under, func(m string) bool { return sent[m] || known[m] })
			if err != nil {
				return nil, err
			}
			roots := []string{under}
			if under == "" {
				// Marmot has nothing recorded under that MRN: the asset is new, a filter leaves it out or the plugin names it differently now. An asset with no recorded holder may belong to it, so those are kept too.
				roots = slices.DeleteFunc(slices.Clone(unsent), func(m string) bool { return len(parents[m]) > 0 })
			} else if part.Type == "" {
				k.under[under] = true
			}
			covered = below(roots)
		}
		if part.Type != "" {
			covered = below(ofType(covered, part.Type))
		}
		if keptFor[part.Reason] == nil {
			reasons = append(reasons, part.Reason)
			keptFor[part.Reason] = map[string]bool{}
		}
		for _, m := range covered {
			cp := assetBaseline[m]
			if cp != nil && cp.Operation != StatusDeleted && !sent[m] && stored[m] != nil {
				k.assets[m] = true
				keptFor[part.Reason][m] = true
			}
		}
	}
	for i, reason := range reasons {
		if i == maxNotReadLines {
			response.Warnings = append(response.Warnings, fmt.Sprintf("%d more parts were not read.", len(reasons)-i))
			break
		}
		response.Warnings = append(response.Warnings, notReadWarning(reason, len(keptFor[reason])))
	}
	return k, nil
}

func notReadWarning(reason string, kept int) string {
	switch kept {
	case 0:
		return reason
	case 1:
		return reason + " Marmot kept the asset it already had from there."
	default:
		return fmt.Sprintf("%s Marmot kept the %d assets it already had from there.", reason, kept)
	}
}

type runLink struct{ kind, source, target string }

type runLinks struct{ before, now []runLink }

// baselineLinks reads the links of the baseline and of this run with the MRN each end has today, and resolves the MRNs the baseline's documents name along with them.
func (s *service) baselineLinks(ctx context.Context, baseline map[string]*plugin.RunCheckpoint, lineage []LineageInput, k *keptParts) (runLinks, error) {
	var out runLinks
	var ends []string
	for key, cp := range baseline {
		if cp.Operation == StatusDeleted {
			continue
		}
		if _, assetMRN, ok := parseDocumentationCheckpointKey(key); ok {
			ends = append(ends, assetMRN)
		} else if kind, source, target, ok := parseLineageCheckpointKey(key); ok {
			out.before = append(out.before, runLink{kind, source, target})
			ends = append(ends, source, target)
		}
	}
	for _, l := range lineage {
		out.now = append(out.now, runLink{strings.ToLower(l.Type), l.Source, l.Target})
		ends = append(ends, l.Source, l.Target)
	}
	slices.Sort(ends)
	ends = slices.Compact(ends)
	resolved, err := s.assetService.ResolveMRNs(ctx, ends)
	if err != nil {
		return out, fmt.Errorf("resolving the links of unread parts: %w", err)
	}
	k.resolved = make(map[string]string, len(ends))
	for i, m := range ends {
		k.resolved[m] = m
		if resolved[i] != "" {
			k.resolved[m] = resolved[i]
		}
	}
	for _, links := range [][]runLink{out.before, out.now} {
		for i, l := range links {
			links[i].source, links[i].target = k.resolved[l.source], k.resolved[l.target]
		}
	}
	return out, nil
}

// knownParent finds the asset an unread part is named by, as it is today or from before the pipeline was given a zone, and returns "" when neither is known.
func (s *service) knownParent(ctx context.Context, under string, known func(string) bool) (string, error) {
	candidates := []string{under}
	if parsed, err := mrn.ParseMRN(under); err == nil && parsed.Zone != "" {
		candidates = append(candidates, parsed.WithZone("").String())
	}
	resolved, err := s.assetService.ResolveMRNs(ctx, candidates)
	if err != nil {
		return "", fmt.Errorf("resolving an unread part: %w", err)
	}
	for i, m := range resolved {
		if m == "" {
			m = candidates[i]
		}
		if known(m) {
			return m, nil
		}
	}
	return "", nil
}

// keeps reports whether a link or document of the baseline that this run did not send belongs to a part it could not read. A link does when either end does, since the unread end may be the one that told of it.
func (k *keptParts) keeps(cp *plugin.RunCheckpoint, key string) bool {
	if k == nil {
		return false
	}
	in := func(m string) bool { return k.assets[m] || k.under[m] }
	switch cp.EntityType {
	case "lineage":
		kind, source, target, ok := parseLineageCheckpointKey(key)
		if !ok {
			return false
		}
		source, target = k.resolved[source], k.resolved[target]
		if kind == containsEdge && k.moved[target] {
			return false
		}
		return in(source) || in(target)
	case "documentation":
		_, assetMRN, ok := parseDocumentationCheckpointKey(key)
		return ok && in(k.resolved[assetMRN])
	}
	return false
}

// takeOver carries the assets an owner's first run could not read into its own baseline, with the contribution the earlier owner made, as that run does with the assets it did read. Without it nobody would ever withdraw them.
func (s *service) takeOver(ctx context.Context, run *plugin.Run, kept *keptParts, assetBaseline map[string]*plugin.RunCheckpoint, writer, legacyWriter string) {
	if kept == nil {
		return
	}
	for m := range kept.assets {
		if err := s.handOver(ctx, m, writer, legacyWriter); err != nil {
			log.Error().Err(err).Str("asset_mrn", m).Msg("Failed to hand over an asset the run could not read")
			continue
		}
		s.keepInBaseline(ctx, run, assetBaseline[m], m)
	}
}

func (s *service) handOver(ctx context.Context, assetMRN, writer, legacyWriter string) error {
	if writer == legacyWriter {
		return nil
	}
	a, err := s.assetService.GetByMRN(ctx, assetMRN)
	if err != nil {
		return err
	}
	contributions, err := s.assetService.Contributions(ctx, a.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(contributions, func(c asset.Contribution) bool { return c.Writer == legacyWriter })
	if i < 0 {
		return nil
	}
	if !slices.ContainsFunc(contributions, func(c asset.Contribution) bool { return c.Writer == writer }) {
		if _, err := s.assetService.Contribute(ctx, a.ID, writer, contributions[i].Role, contributions[i].Fields, true); err != nil {
			return err
		}
	}
	_, err = s.assetService.Withdraw(ctx, a.ID, legacyWriter)
	return err
}
