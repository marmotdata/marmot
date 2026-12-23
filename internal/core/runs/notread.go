package runs

import (
	"context"
	"fmt"
	"maps"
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

// placeEntity is the kind of checkpoint that remembers where a kept asset belongs when what held it is gone. It is a kind of its own because it was never lineage: no pipeline sent it and none may remove a link for it.
const placeEntity = "place"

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
	// left are the CONTAINS links to assets the run found inside another asset than before, which are not kept.
	left map[runLink]bool
	// places are the keys of the places the next run needs to find a kept asset again.
	places map[string]bool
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
	k := &keptParts{assets: map[string]bool{}, under: map[string]bool{}, left: map[runLink]bool{}, places: map[string]bool{}}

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
	before, now := map[string][]string{}, map[string][]string{}
	for _, l := range slices.Concat(links.before, links.places) {
		known[l.source], known[l.target] = true, true
		if l.kind == containsEdge {
			before[l.target] = append(before[l.target], l.source)
		}
	}
	for _, l := range links.now {
		if l.kind == containsEdge {
			now[l.target] = append(now[l.target], l.source)
		}
	}
	for m, holders := range before {
		if sent[m] {
			for _, h := range leftHolders(holders, now[m]) {
				k.left[runLink{containsEdge, h, m}] = true
			}
		}
	}
	// What sits inside what: where the run found an asset, and where earlier runs did unless it left there.
	children, holders := map[string][]string{}, map[string][]string{}
	for _, l := range slices.Concat(links.before, links.places, links.now) {
		if l.kind == containsEdge && !k.left[l] {
			children[l.source] = append(children[l.source], l.target)
			holders[l.target] = append(holders[l.target], l.source)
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

	ofType := func(mrns []string, assetType string) []string {
		segment := mrn.Asset(assetType, "", "").Type
		return slices.DeleteFunc(slices.Clone(mrns), func(m string) bool {
			if stored[m] != nil && strings.EqualFold(stored[m].Type, assetType) {
				return false
			}
			// Another plugin may have named the type of a shared asset otherwise, and one that is gone may still hold others, but the MRN holds this plugin's type.
			parsed, err := mrn.ParseMRN(m)
			return err != nil || parsed.Type != segment
		})
	}

	// Parts with the same reason read as one line. An asset kept for one of them is true when it is known to be in the part and false when it is a guess.
	var reasons []string
	keptFor := map[string]map[string]bool{}
	var unread []string
	for m := range known {
		if !sent[m] {
			unread = append(unread, m)
		}
	}
	slices.Sort(unread)
	keep := func(reason string, mrns []string, isKnown bool) {
		for _, m := range mrns {
			cp := assetBaseline[m]
			if cp != nil && cp.Operation != StatusDeleted && !sent[m] && stored[m] != nil {
				k.assets[m] = true
				keptFor[reason][m] = keptFor[reason][m] || isKnown
			}
		}
	}
	isNew := newHolders(links, known, sent)
	for _, part := range parts {
		if keptFor[part.Reason] == nil {
			reasons = append(reasons, part.Reason)
			keptFor[part.Reason] = map[string]bool{}
		}
		if part.Under == "" {
			keep(part.Reason, below(children, ofType(unread, part.Type)), true)
			continue
		}
		under, err := s.knownParent(ctx, part.Under, func(m string) bool { return sent[m] || known[m] })
		if err != nil {
			return nil, err
		}
		if under != "" {
			inside := below(children, []string{under})
			if part.Type != "" {
				inside = below(children, ofType(inside, part.Type))
			} else {
				k.under[under] = true
			}
			keep(part.Reason, inside, true)
		}

		// A run never removes what it could not read. An asset may be in the part unless earlier runs told that it is somewhere else, so those are kept as well.
		var maybe []string
		if under == "" {
			// Marmot has nothing recorded under that MRN: the asset is new, a filter leaves it out or the plugin names it differently now.
			maybe = below(children, slices.DeleteFunc(slices.Clone(unsent), func(m string) bool { return len(before[m]) > 0 }))
			if part.Type != "" {
				maybe = below(children, ofType(maybe, part.Type))
			}
		}
		holderType := typeOf(part.Under)
		if part.Type != "" {
			// Somewhere else is inside another asset of the same type as the one the part is under. Later runs with this part come to the same answer, so nothing has to be remembered.
			maybe = append(maybe, below(children, slices.DeleteFunc(ofType(unsent, part.Type), func(m string) bool {
				return slices.ContainsFunc(below(holders, []string{m})[1:], func(h string) bool { return typeOf(h) == holderType })
			}))...)
		} else if isNew[holderType] {
			// This run is the first to tell what is inside assets of this type, so the ones it did not send may be in this one. The next run has to know that, since by then the type is no longer new.
			if under == "" {
				under = part.Under
			}
			var tops []string
			for _, m := range unsent {
				if stored[m] != nil && typeOf(m) != holderType && !slices.ContainsFunc(before[m], func(h string) bool { return !sent[h] }) {
					tops = append(tops, m)
					k.places[placeKey(under, m)] = true
				}
			}
			maybe = append(maybe, below(children, tops)...)
		}
		keep(part.Reason, maybe, false)
	}
	k.rememberPlaces(links, sent)

	for i, reason := range reasons {
		if i == maxNotReadLines {
			response.Warnings = append(response.Warnings, fmt.Sprintf("More was not read, for reasons not shown here: %d.", len(reasons)-i))
			break
		}
		response.Warnings = append(response.Warnings, notReadWarning(reason, keptFor[reason]))
	}
	return k, nil
}

func placeKey(holder, assetMRN string) string { return placeEntity + ":" + holder + " -> " + assetMRN }

// parseLinkKey splits the key of a link or of a place, which reads as a CONTAINS link.
func parseLinkKey(key string) (kind, source, target string, ok bool) {
	if place, found := strings.CutPrefix(key, placeEntity+":"); found {
		source, target, ok = strings.Cut(place, " -> ")
		return containsEdge, source, target, ok
	}
	return parseLineageCheckpointKey(key)
}

// typeOf is the asset type an MRN names.
func typeOf(m string) string {
	parsed, _ := mrn.ParseMRN(m)
	return parsed.Type
}

// newHolders lists the asset types this run sends for the first time, or sends for the first time with something inside, such as namespaces once a setting turns them on.
func newHolders(links runLinks, known, sent map[string]bool) map[string]bool {
	existed, held, out := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for m := range known {
		existed[typeOf(m)] = true
	}
	for _, l := range slices.Concat(links.before, links.places) {
		if l.kind == containsEdge {
			held[typeOf(l.source)] = true
		}
	}
	for m := range sent {
		if !existed[typeOf(m)] {
			out[typeOf(m)] = true
		}
	}
	for _, l := range links.now {
		if l.kind == containsEdge && !held[typeOf(l.source)] {
			out[typeOf(l.source)] = true
		}
	}
	return out
}

// leftHolders lists the holders an asset is no longer in, given the ones it had before and the ones the run found. Shared storage is inside every machine and a guest is inside both its node and its pool, so an asset left a holder only when that was its only one of the type and it has a new one of the same type.
func leftHolders(before, now []string) []string {
	had, arrived := map[string]int{}, map[string]bool{}
	for _, h := range before {
		had[typeOf(h)]++
	}
	for _, h := range now {
		if !slices.Contains(before, h) {
			arrived[typeOf(h)] = true
		}
	}
	var left []string
	for _, h := range before {
		if t := typeOf(h); had[t] == 1 && arrived[t] && !slices.Contains(now, h) {
			left = append(left, h)
		}
	}
	return left
}

// below lists everything inside the given assets, themselves included. It looks past the ones the run sent.
func below(children map[string][]string, roots []string) []string {
	seen := map[string]bool{}
	var out []string
	for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
		if m := queue[0]; !seen[m] {
			seen[m] = true
			out = append(out, m)
			queue = append(queue, children[m]...)
		}
	}
	return out
}

// rememberPlaces notes what every kept asset was inside of, all the way up, where the links the next run will know no longer tell, such as for a disk whose guest the run found gone. The next run may name the unread part in another way, so this does not depend on how this one did.
func (k *keptParts) rememberPlaces(links runLinks, sent map[string]bool) {
	// known are the links the next run finds in this run's checkpoints anyway.
	known := map[runLink]bool{}
	for _, l := range links.now {
		known[l] = true
	}
	for _, l := range links.before {
		known[l] = known[l] || k.keepsLink(l)
	}
	holders := map[string][]runLink{}
	for _, l := range slices.Concat(links.before, links.places, links.now) {
		if l.kind == containsEdge && !k.left[l] {
			holders[l.target] = append(holders[l.target], l)
		}
	}
	seen := map[string]bool{}
	for queue := slices.Collect(maps.Keys(k.assets)); len(queue) > 0; queue = queue[1:] {
		m := queue[0]
		if seen[m] {
			continue
		}
		seen[m] = true
		for _, l := range holders[m] {
			// Where the run found an asset it sent is all there is to know about that one.
			if !known[l] && sent[m] {
				continue
			}
			if !known[l] {
				k.places[placeKey(l.source, m)] = true
			}
			queue = append(queue, l.source)
		}
	}
}

func notReadWarning(reason string, kept map[string]bool) string {
	known, guessed := 0, 0
	for _, isKnown := range kept {
		if isKnown {
			known++
		} else {
			guessed++
		}
	}
	count := func(n int, one, more string) string {
		if n == 1 {
			return one
		}
		return fmt.Sprintf(more, n)
	}
	switch {
	case len(kept) == 0:
		return reason
	case known == 0:
		return reason + " Marmot has no record of what was there, so it kept " + count(guessed, "an asset", "%d assets") + " that may belong to it."
	}
	line := reason + " Marmot kept the " + count(known, "asset", "%d assets") + " it already had from there"
	if guessed > 0 {
		line += ", and " + count(guessed, "one", "%d") + " more that may belong to it"
	}
	return line + "."
}

type runLink struct{ kind, source, target string }

// runLinks are the links of the baseline, the places it remembers and the links of this run.
type runLinks struct{ before, places, now []runLink }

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
		} else if kind, source, target, ok := parseLinkKey(key); ok {
			if cp.EntityType == placeEntity {
				out.places = append(out.places, runLink{kind, source, target})
			} else {
				out.before = append(out.before, runLink{kind, source, target})
			}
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
	for _, links := range [][]runLink{out.before, out.places, out.now} {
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
	switch cp.EntityType {
	case "lineage":
		kind, source, target, ok := parseLineageCheckpointKey(key)
		if !ok {
			return false
		}
		return k.keepsLink(runLink{kind, k.resolved[source], k.resolved[target]})
	case "documentation":
		_, assetMRN, ok := parseDocumentationCheckpointKey(key)
		return ok && k.in(k.resolved[assetMRN])
	}
	return false
}

func (k *keptParts) in(m string) bool { return k.assets[m] || k.under[m] }

func (k *keptParts) keepsLink(l runLink) bool {
	return !k.left[l] && (k.in(l.source) || k.in(l.target))
}

// mayTakeOver reports whether an owner's first run may keep the unread parts of the baseline it found. The same person's runs in another zone read another system, so nothing of theirs is this run's to keep.
func mayTakeOver(baselineOwner string) bool {
	_, zone, _ := strings.Cut(baselineOwner, "/")
	return zone == ""
}

// takeOver carries the assets an owner's first run could not read into its own baseline. The runs from before runs had owners can't come back, so their contribution becomes this owner's and is withdrawn like any other later. The same person's runs without a zone may read another system still, so theirs stays until this owner reads the asset, which the checkpoint remembers.
func (s *service) takeOver(ctx context.Context, run *plugin.Run, kept *keptParts, assetBaseline map[string]*plugin.RunCheckpoint, baselineOwner string) {
	if kept == nil {
		return
	}
	for m := range kept.assets {
		cp := *assetBaseline[m]
		if baselineOwner != "" {
			hash := ""
			if len(cp.SourceFields) > 0 {
				hash = cp.SourceFields[0]
			}
			cp.SourceFields = []string{hash, baselineOwner}
		} else if err := s.handOver(ctx, m, run); err != nil {
			log.Error().Err(err).Str("asset_mrn", m).Msg("Failed to hand over an asset the run could not read")
			continue
		}
		s.keepInBaseline(ctx, run, &cp, m)
	}
}

// heldFor names the earlier owner whose contribution an asset in the baseline still has, because this owner has never read it.
func heldFor(cp *plugin.RunCheckpoint) string {
	if cp == nil || cp.Operation == StatusDeleted || len(cp.SourceFields) < 2 {
		return ""
	}
	return cp.SourceFields[1]
}

// handOver gives the run's owner the contribution runs from before owners made to an asset. When another owner took that over already, this one gets a copy, so neither can remove what the other still can't read.
func (s *service) handOver(ctx context.Context, assetMRN string, run *plugin.Run) error {
	writer, ownerless := WriterKey(run.PipelineName, run.SourceName, run.Owner), WriterKey(run.PipelineName, run.SourceName, "")
	a, err := s.assetService.GetByMRN(ctx, assetMRN)
	if err != nil {
		return err
	}
	contributions, err := s.assetService.Contributions(ctx, a.ID)
	if err != nil {
		return err
	}
	from := slices.IndexFunc(contributions, func(c asset.Contribution) bool { return c.Writer == ownerless })
	if from < 0 {
		from = slices.IndexFunc(contributions, func(c asset.Contribution) bool { return strings.HasPrefix(c.Writer, ownerless+"#") })
	}
	if from < 0 {
		return nil
	}
	if !slices.ContainsFunc(contributions, func(c asset.Contribution) bool { return c.Writer == writer }) {
		if _, err := s.assetService.Contribute(ctx, a.ID, writer, contributions[from].Role, contributions[from].Fields, true); err != nil {
			return err
		}
	}
	if contributions[from].Writer != ownerless {
		return nil
	}
	_, err = s.assetService.Withdraw(ctx, a.ID, ownerless)
	return err
}
