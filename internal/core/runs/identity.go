package runs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/safetext"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// WriterKey names the contribution a pipeline run makes to the assets it finds. Runs from before runs had owners have no owner and share the pipeline and source alone. The source is encoded so that a community plugin's "<owner>/<name>" adds no slash to the key: pipeline "p" with source "alice/foo" and pipeline "p/alice" with source "foo" get different keys, and the key of every core plugin is what it was.
func WriterKey(pipelineName, sourceName, owner string) string {
	key := "run:" + pipelineName + "/" + asset.EncodeWriterSource(sourceName)
	if owner != "" {
		key += "#" + owner
	}
	return key
}

// isInZone reports whether an MRN names something in a zone, given as the pipeline's config writes it.
func isInZone(assetMRN, zone string) bool {
	m, err := mrn.ParseMRN(assetMRN)
	return err == nil && m.Zone != "" && m.WithZone(zone).String() == m.String()
}

// writerPrefix matches every run contribution of a pipeline, whatever the source or owner.
func writerPrefix(pipelineName string) string {
	return "run:" + pipelineName + "/"
}

// writerRole ranks a plugin's contributions: one that federates assets other systems own, such as Trino or OpenMetadata, ranks below the system's own plugin, and a community plugin ranks below both.
func writerRole(sourceName string) string {
	if plugin.IsCommunityID(sourceName) {
		return asset.RoleCommunity
	}
	if entry, err := plugin.GetRegistry().Get(sourceName); err == nil && entry.Meta.Federates {
		return asset.RoleFederated
	}
	return asset.RoleNative
}

// unresolvedHeirs holds the MRNs of old assets several of this run's assets could be. They are kept out of stale removal until someone merges them into the right asset, because removing them would lose everything people added to them.
type unresolvedHeirs map[string]bool

// assetIdentity is what a run worked out about who one of its assets is.
type assetIdentity struct {
	mrn       string
	err       string
	existing  *asset.Asset
	movedFrom string
	// was is the asset a run removed lately that this one is.
	was *asset.Removed
}

// resolveAssetIdentities works out the MRN of every asset in a run and which existing asset, if any, it is. An asset whose MRN another asset in the same run also has is failed rather than silently merged with it. An asset not found under its MRN may be one the catalog holds under an MRN an earlier plugin version gave it, either declared in PreviousMRNs or the legacy type, provider and name form; that asset is moved to the new MRN so it keeps its id and everything attached to it. When several assets in the run could be the same old asset, the one whose metadata matches it best takes it over, and if none stands out none does.
// An asset that is there under its MRN already takes in what people did to the one the plugin says it was before, unless another source than writers still describes that one.
// claimable, when not nil, decides which old assets the run may move at all: a community plugin's run may only move its own.
func (s *service) resolveAssetIdentities(ctx context.Context, assets []CreateAssetInput, response *ProcessAssetsResponse, claimable func(*asset.Asset) bool, writers ...string) ([]assetIdentity, unresolvedHeirs, error) {
	ids := make([]assetIdentity, len(assets))
	unresolved := unresolvedHeirs{}

	var toResolve []string
	var at []int
	for i, ast := range assets {
		if len(ast.Providers) == 0 {
			ids[i].err = "asset has no provider"
			continue
		}
		raw := mrn.New(ast.Type, ast.Providers[0], ast.Name)
		if ast.MRN != nil && *ast.MRN != "" {
			raw = *ast.MRN
		}
		canonical, err := asset.CanonicalMRN(raw)
		if err != nil {
			ids[i].err = err.Error()
			continue
		}
		toResolve = append(toResolve, canonical)
		at = append(at, i)
	}
	resolved, err := s.assetService.ResolveMRNs(ctx, toResolve)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving asset MRNs: %w", err)
	}
	for k, i := range at {
		ids[i].mrn = resolved[k]
	}

	first := map[string]int{}
	for i := range ids {
		if ids[i].err != "" || ids[i].mrn == "" {
			continue
		}
		if j, ok := first[ids[i].mrn]; ok {
			ids[i].err = fmt.Sprintf("another asset in this run, %q, has the same MRN %s; the plugin has to tell them apart, for example by schema or database", assets[j].Name, ids[i].mrn)
			continue
		}
		first[ids[i].mrn] = i
	}

	produced := make([]string, 0, len(first))
	for m := range first {
		produced = append(produced, m)
	}
	existing, err := s.assetService.GetByMRNs(ctx, produced)
	if err != nil {
		return nil, nil, fmt.Errorf("fetching existing assets: %w", err)
	}
	for i := range ids {
		if ids[i].err == "" && ids[i].mrn != "" {
			ids[i].existing = existing[ids[i].mrn]
		}
	}

	// Every asset in the run lists where it may have lived before, the ones that already exist too, so an old asset several of them could be is recognised on every run until someone merges it, not only on the run that first created them.
	candidates := make([][]string, len(ids))
	var allCandidates []string
	for i, ast := range assets {
		// An attach-only asset only adds to what another source discovered, so it never takes over an old asset; that is the owning plugin's call.
		if ids[i].err != "" || ids[i].mrn == "" || ast.AttachOnly {
			continue
		}
		candidates[i] = previousMRNs(ast, ids[i].mrn)
		allCandidates = append(allCandidates, candidates[i]...)
	}
	if len(allCandidates) == 0 {
		return ids, unresolved, nil
	}
	// Exact matches only: an asset that has already moved away from a candidate MRN belongs to whoever moved it, and following its alias would let a second system of the same name take it over.
	found, err := s.assetService.GetByExactMRNs(ctx, allCandidates)
	if err != nil {
		return nil, nil, fmt.Errorf("fetching assets under previous MRNs: %w", err)
	}

	claims := map[string][]int{}
	byID := map[string]*asset.Asset{}
	for i := range ids {
		for _, c := range candidates[i] {
			a := found[c]
			if a == nil || a.MRN == nil {
				continue
			}
			// An asset this run still produces under its own MRN is not up for grabs.
			if _, stillProduced := first[*a.MRN]; stillProduced {
				continue
			}
			if ids[i].existing != nil && ids[i].existing.ID == a.ID {
				continue
			}
			if claimable != nil && !claimable(a) {
				continue
			}
			if !mayHaveBeen(assets[i], ids[i].mrn, a) {
				continue
			}
			claims[a.ID] = append(claims[a.ID], i)
			byID[a.ID] = a
			break
		}
	}
	// An asset that already exists under its own MRN only counts towards ambiguity; it never takes over another.
	for id, claimants := range claims {
		open := 0
		for _, i := range claimants {
			if ids[i].existing == nil {
				open++
			}
		}
		if open == 0 && len(claimants) > 1 {
			unresolved[*byID[id].MRN] = true
			delete(claims, id)
		}
	}

	claimed := make([]string, 0, len(claims))
	for id := range claims {
		claimed = append(claimed, id)
	}
	sort.Strings(claimed)
	for _, assetID := range claimed {
		old := byID[assetID]
		if only := claims[assetID][0]; len(claims[assetID]) == 1 && ids[only].existing != nil && isDeclared(assets[only], *old.MRN) {
			own, err := s.takeIn(ctx, old, ids[only].existing, writers)
			if err != nil {
				log.Warn().Err(err).Str("from", *old.MRN).Str("to", ids[only].mrn).Msg("Failed to merge an asset into the one it is now")
			} else {
				if own {
					ids[only].movedFrom = *old.MRN
				}
				continue
			}
		}
		winner := pickHeir(assets, claims[assetID], old)
		if winner >= 0 && ids[winner].existing != nil {
			winner = -1
		}
		if winner < 0 {
			names := make([]string, 0, len(claims[assetID]))
			for _, i := range claims[assetID] {
				names = append(names, ids[i].mrn)
			}
			unresolved[*old.MRN] = true
			response.Warnings = append(response.Warnings, fmt.Sprintf("%s could be any of %s; it was left as it is and they were created as new assets. Merge it into the right one to keep what was added to it", *old.MRN, strings.Join(names, ", ")))
			continue
		}
		if err := s.assetService.MoveMRN(ctx, assetID, ids[winner].mrn, "renamed"); err != nil {
			log.Warn().Err(err).Str("from", *old.MRN).Str("to", ids[winner].mrn).Msg("Failed to move asset to its new MRN")
			continue
		}
		moved, err := s.assetService.Get(ctx, assetID)
		if err != nil {
			return nil, nil, fmt.Errorf("reading moved asset: %w", err)
		}
		ids[winner].existing = moved
		ids[winner].movedFrom = *old.MRN
	}
	return ids, unresolved, nil
}

// findRemoved works out which assets the run is about to create are ones a run removed lately: by the MRN, by one the asset had before and last by one the removed asset had before, when that leaves one of each. mayTake, when not nil, decides which of them the run may bring back. A run never fails over it.
func (s *service) findRemoved(ctx context.Context, assets []CreateAssetInput, ids []assetIdentity, mayTake func(asset.Removed) bool) {
	sent := map[string]bool{}
	previous := map[int][]string{}
	var asked []string
	for i, ast := range assets {
		if ids[i].err != "" || ids[i].mrn == "" {
			continue
		}
		sent[ids[i].mrn] = true
		if ids[i].existing != nil || ids[i].was != nil || ast.AttachOnly {
			continue
		}
		previous[i] = previousMRNs(ast, ids[i].mrn)
		asked = append(append(asked, ids[i].mrn), previous[i]...)
	}
	if len(asked) == 0 {
		return
	}
	removed, err := s.assetService.Removed(ctx, asked)
	if err != nil {
		log.Warn().Err(err).Msg("Could not look for assets that were removed lately, so what this run creates is new")
		return
	}
	if mayTake != nil {
		removed = slices.DeleteFunc(removed, func(r asset.Removed) bool { return !mayTake(r) })
	}
	now, before := map[string][]int{}, map[string][]int{}
	for k, r := range removed {
		now[r.MRN] = append(now[r.MRN], k)
		for _, m := range r.OldMRNs {
			before[m] = append(before[m], k)
		}
	}
	taken := map[int]bool{}
	// Each round gives an asset to the only one that could be it.
	for _, couldBe := range []func(i int) []int{
		func(i int) []int { return now[ids[i].mrn] },
		func(i int) []int {
			for _, m := range previous[i] {
				if len(now[m]) > 0 {
					return now[m]
				}
			}
			return nil
		},
		func(i int) []int { return before[ids[i].mrn] },
	} {
		claims := map[int][]int{}
		for i := range previous {
			if found := couldBe(i); ids[i].was == nil && len(found) == 1 && !taken[found[0]] {
				claims[found[0]] = append(claims[found[0]], i)
			}
		}
		for k, claimants := range claims {
			taken[k] = true
			if len(claimants) > 1 {
				continue
			}
			was := removed[k]
			// An MRN another asset of the run has now is that one's.
			was.OldMRNs = slices.DeleteFunc(append(slices.Clone(was.OldMRNs), was.MRN), func(m string) bool { return sent[m] })
			ids[claimants[0]].was = &was
		}
	}
}

// errAwayUnread fails what a run is about to create when it can't tell whether people had written on it, as among that may be the marks that keep it from a model.
const errAwayUnread = "could not check what people had written on it before, so the next run tries again"

// findPutAway works out which assets the run is about to create had been written on when a run removed them: by the MRN they had, one they had before or the same without a zone. What the plugin says the asset was before gives it the marks alone, as does the MRN of one that had another since. An MRN guessed from a name counts for nothing, as anybody can name an item so.
func (s *service) findPutAway(ctx context.Context, assets []CreateAssetInput, ids []assetIdentity, writers ...string) {
	before := map[int][]string{}
	var asked []string
	for i, ast := range assets {
		if ids[i].err != "" || ids[i].mrn == "" || ids[i].existing != nil || ast.AttachOnly {
			continue
		}
		before[i] = []string{ids[i].mrn}
		for _, m := range previousMRNs(ast, ids[i].mrn) {
			if withoutZone(ids[i].mrn) == m || isDeclared(ast, m) {
				before[i] = append(before[i], m)
			}
		}
		asked = append(asked, before[i]...)
	}
	if len(asked) == 0 {
		return
	}
	away, err := s.assetService.PutAway(ctx, asked, writers...)
	if err != nil {
		log.Error().Err(err).Msg("Could not look for what people wrote on removed assets, so this run creates nothing")
		for i := range before {
			ids[i].err = errAwayUnread
		}
		return
	}
	if len(away) == 0 {
		return
	}
	now, old := map[string]int{}, map[string]int{}
	for k, r := range away {
		now[r.MRN] = k
		for _, m := range r.OldMRNs {
			if _, taken := old[m]; !taken {
				old[m] = k
			}
		}
	}
	taken := map[int]bool{}
	for round, had := range []map[string]int{now, old} {
		for i := range assets {
			for _, m := range before[i] {
				k, is := had[m]
				if !is || ids[i].was != nil {
					continue
				}
				was := away[k]
				// A name it had before may be something else's by now, but for its own without a zone.
				if was.Words && (taken[k] || m != ids[i].mrn && m != withoutZone(ids[i].mrn) || round > 0 && m != withoutZone(was.MRN)) {
					was.Words, was.Marks, was.Off = false, true, "{}"
				}
				taken[k] = taken[k] || was.Words
				ids[i].was = &was
			}
		}
	}
}

// withoutZone is an MRN without its zone, or nothing when it has none.
func withoutZone(assetMRN string) string {
	m, err := mrn.ParseMRN(assetMRN)
	if err != nil || m.Zone == "" {
		return ""
	}
	return m.WithZone("").String()
}

// mayHaveBeen reports whether an asset under an earlier MRN can be this one. The MRN guessed from the name only counts for an asset whose own MRN was made from its name, or an item whose title is another item's ID would take that one over.
func mayHaveBeen(ast CreateAssetInput, current string, old *asset.Asset) bool {
	if isDeclared(ast, *old.MRN) || withoutZone(current) == *old.MRN {
		return true
	}
	if old.Name == nil || len(ast.Providers) == 0 {
		return false
	}
	own, err := asset.CanonicalMRN(mrn.New(ast.Type, ast.Providers[0], *old.Name))
	return err == nil && own == *old.MRN
}

// isDeclared reports whether the plugin itself names an MRN as one the asset had before, rather than Marmot guessing it from the asset's name.
func isDeclared(ast CreateAssetInput, oldMRN string) bool {
	return slices.ContainsFunc(ast.PreviousMRNs, func(m string) bool {
		c, err := asset.CanonicalMRN(m)
		return err == nil && c == oldMRN
	})
}

// takeIn merges an asset into the one it is now when people did something to it. It reports false otherwise, and leaves both alone: what another source describes is something else, and what is left of the rest goes as anything the run no longer finds.
func (s *service) takeIn(ctx context.Context, old, now *asset.Asset, writers []string) (bool, error) {
	contribs, err := s.assetService.Contributions(ctx, old.ID)
	if err != nil {
		return false, err
	}
	for _, c := range contribs {
		if c.Role != asset.RoleReference && !c.Edited() && !slices.Contains(writers, c.Writer) {
			return false, nil
		}
	}
	kept, err := s.assetService.KeptByPeople(ctx, old.ID)
	if err != nil || !kept {
		return false, err
	}
	_, err = s.assetService.Merge(ctx, old.ID, now.ID)
	return err == nil, err
}

// heldElsewhere reports whether an attach-only asset has something to attach to: an asset that another writer describes with more than a lineage mention or a person's edit, or one from before contributions were recorded that is not a stub and isn't kept for what people wrote. An asset only this run's own pipeline keeps alive, such as a table whose own plugin has since stopped finding it, does not count, so the run's contribution is withdrawn rather than left as a stand-in.
func (s *service) heldElsewhere(ctx context.Context, existing *asset.Asset, writers ...string) (bool, error) {
	if existing == nil {
		return false, nil
	}
	contribs, err := s.assetService.Contributions(ctx, existing.ID)
	if err != nil {
		return false, err
	}
	if len(contribs) == 0 {
		if existing.IsStub {
			return false, nil
		}
		// One kept only for what people wrote on it has no source either.
		written, err := s.assetService.WrittenByPeople(ctx, existing.ID)
		return !written, err
	}
	for _, c := range contribs {
		if c.Role != asset.RoleReference && !c.Edited() && !slices.Contains(writers, c.Writer) {
			return true, nil
		}
	}
	return false, nil
}

// previousMRNs lists the MRNs an asset may be stored under from before, best first: what the plugin declares, the legacy form built from its name, and the same MRN without a zone for a pipeline that has just been given one.
func previousMRNs(ast CreateAssetInput, current string) []string {
	var out []string
	add := func(m string) {
		c, err := asset.CanonicalMRN(m)
		if err == nil && c != current && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, p := range ast.PreviousMRNs {
		add(p)
	}
	if parsed, err := mrn.ParseMRN(current); err == nil && parsed.Zone != "" {
		add(parsed.WithZone("").String())
	}
	if len(ast.Providers) > 0 {
		add(mrn.New(ast.Type, ast.Providers[0], ast.Name))
	}
	return out
}

// pickHeir chooses which of several new assets takes over an old one: the one sharing the most metadata values with it, or -1 when that does not single one out.
func pickHeir(assets []CreateAssetInput, claimants []int, old *asset.Asset) int {
	if len(claimants) == 1 {
		return claimants[0]
	}
	best, bestScore, tied := -1, -1, false
	for _, i := range claimants {
		score := 0
		for k, v := range assets[i].Metadata {
			if ov, ok := old.Metadata[k]; ok && fmt.Sprint(ov) == fmt.Sprint(v) {
				score++
			}
		}
		switch {
		case score > bestScore:
			best, bestScore, tied = i, score, false
		case score == bestScore:
			tied = true
		}
	}
	if tied || bestScore <= 0 {
		return -1
	}
	return best
}

// currentAssetCheckpoints keys a baseline's asset checkpoints by the MRN each asset has today, so a checkpoint written under a legacy MRN or one the asset has since moved from still counts.
func (s *service) currentAssetCheckpoints(ctx context.Context, checkpoints map[string]*plugin.RunCheckpoint) (map[string]*plugin.RunCheckpoint, error) {
	keys := make([]string, 0, len(checkpoints))
	for k, cp := range checkpoints {
		if cp.EntityType == "asset" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	resolved, err := s.assetService.ResolveMRNs(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("resolving checkpoint MRNs: %w", err)
	}
	out := make(map[string]*plugin.RunCheckpoint, len(keys))
	for i, k := range keys {
		cp := checkpoints[k]
		m := resolved[i]
		if m == "" {
			m = k
		}
		// Of two MRNs of one asset, what was written last is what the catalog holds.
		if prev, ok := out[m]; ok && prev.Operation != StatusDeleted && (cp.Operation == StatusDeleted || !cp.CreatedAt.After(prev.CreatedAt)) {
			continue
		}
		out[m] = cp
	}
	return out, nil
}

// removeStale withdraws this run's contribution from every asset its baseline had and this run did not find. An asset is deleted only when no other writer still contributes to it: another pipeline, an import, a person or Terraform. What people wrote on it is put away. It returns how many left with such words and how many could not be removed.
func (s *service) removeStale(ctx context.Context, run *plugin.Run, runID, writer string, baseline map[string]*plugin.RunCheckpoint, current []string, keep map[string]bool, response *ProcessAssetsResponse) (away, stuck int) {
	seen := make(map[string]bool, len(current))
	for _, m := range current {
		seen[m] = true
	}
	for m := range keep {
		if cp, ok := baseline[m]; ok && cp.Operation != StatusDeleted && !seen[m] {
			// Still in this run's baseline so the next run protects it again, until it is merged or its part of the source is read.
			if err := s.AddCheckpoint(ctx, runID, "asset", m, StatusUnchanged, cp.SourceFields); err != nil {
				log.Error().Err(err).Str("entity_mrn", m).Msg("Failed to keep an asset in the baseline")
			}
			seen[m] = true
		}
	}
	stale := make([]string, 0)
	for m, cp := range baseline {
		// An asset only an earlier owner's runs ever read stays with them.
		if cp.Operation != StatusDeleted && !seen[m] && heldFor(cp) == "" {
			stale = append(stale, m)
		}
	}
	if len(stale) == 0 {
		return 0, 0
	}
	sort.Strings(stale)
	found, err := s.assetService.GetByMRNs(ctx, stale)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read stale assets, keeping them for the next run")
		for _, m := range stale {
			s.keepInBaseline(ctx, run, baseline[m], m)
		}
		return 0, 0
	}

	for _, staleMRN := range stale {
		kept := false
		if a := found[staleMRN]; a != nil {
			left, err := s.assetService.WithdrawByRun(ctx, a.ID, writer)
			switch {
			case err != nil:
				log.Error().Err(err).Str("asset_mrn", staleMRN).Msg("Failed to withdraw stale asset, keeping it for the next run")
				stuck++
				s.keepInBaseline(ctx, run, baseline[staleMRN], staleMRN)
				continue
			case left.Deleted():
				if left.PutAway {
					away++
				}
				response.StaleEntitiesRemoved = append(response.StaleEntitiesRemoved, staleMRN)
			case left.Entry:
				kept = true
			default:
				response.StaleContributionsWithdrawn = append(response.StaleContributionsWithdrawn, staleMRN)
			}
		}

		entity := &RunEntity{
			ID:         uuid.New().String(),
			RunID:      runID,
			EntityType: "asset",
			EntityMRN:  staleMRN,
			Status:     StatusDeleted,
			CreatedAt:  time.Now(),
		}
		// A knowledge entry people stand behind stays, and is not among what the run deleted.
		if !kept {
			if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
				log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", staleMRN).Msg("Failed to add deleted run entity")
			}
		}
		if err := s.AddCheckpoint(ctx, runID, "asset", staleMRN, StatusDeleted, []string{}); err != nil {
			log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", staleMRN).Msg("Failed to add deleted checkpoint")
		}
	}
	return away, stuck
}

// awayWarnings says how many of the assets this run no longer sent left with what people wrote on them, how many could not, and how many people had written on while another source sent them. It names none, as the source may have closed them to those who read the run.
func awayWarnings(away, stuck, marked int) []string {
	var out []string
	if away > 0 {
		out = append(out, fmt.Sprintf("The source no longer sends %s people had written on. What they wrote left Marmot with it and comes back with it. Check the login and filter of the pipeline if that was not meant. `marmot put-away` lists what is away", countItems(away)))
	}
	if stuck > 0 {
		out = append(out, fmt.Sprintf("%s the source no longer sends could not be removed. The next run tries again", countItems(stuck)))
	}
	if marked > 0 {
		out = append(out, fmt.Sprintf("People had written on %s while another pipeline sent them. They have their tags, terms and column marks again, and the rest stays put away until an administrator gives it back with `marmot put-away`", countItems(marked)))
	}
	return out
}

func countItems(n int) string {
	if n == 1 {
		return "1 item"
	}
	return fmt.Sprintf("%d items", n)
}

// lineageCheckpointKey names an edge in a run's checkpoints. MRNs never hold whitespace, so " -> " cannot occur inside either end and the key splits back cleanly.
func lineageCheckpointKey(lineageType, source, target string) string {
	return "lineage:" + strings.ToLower(lineage.Relation(lineageType)) + ":" + source + " -> " + target
}

// linkKeyNow is the key an earlier release wrote, in the spelling a link's type has now.
func linkKeyNow(key string) string {
	if lineageType, source, target, ok := parseLineageCheckpointKey(key); ok {
		return lineageCheckpointKey(lineageType, source, target)
	}
	return key
}

// parseLineageCheckpointKey splits a key from lineageCheckpointKey.
func parseLineageCheckpointKey(key string) (lineageType, source, target string, ok bool) {
	rest, found := strings.CutPrefix(key, "lineage:")
	if !found {
		return "", "", "", false
	}
	lineageType, rest, found = strings.Cut(rest, ":")
	if !found {
		return "", "", "", false
	}
	source, target, found = strings.Cut(rest, " -> ")
	return lineageType, source, target, found
}

func documentationCheckpointKey(docType, assetMRN string) string {
	return "documentation:" + strings.ToLower(docType) + ":" + assetMRN
}

// contributionFields is what a run's asset says, in the shape contributions are stored.
func contributionFields(ast CreateAssetInput) asset.ContributionFields {
	name := ast.Name
	return asset.ContributionFields{
		Name:          &name,
		Type:          ast.Type,
		Providers:     ast.Providers,
		Description:   ast.Description,
		Metadata:      ast.Metadata,
		Schema:        convertSchemaToStringMap(ast.Schema),
		Tags:          ast.Tags,
		ExternalLinks: convertToAssetExternalLinks(ast.ExternalLinks),
		Query:         ast.Query,
		QueryLanguage: ast.QueryLanguage,
	}
}

func firstProvider(providers []string) string {
	if len(providers) == 0 {
		return ""
	}
	return providers[0]
}

// RecordZoneBindings stores the hosts a run's plugin reported connecting to and the zone each belongs to. A community plugin's bindings are stored only when it was approved for them, and only for hosts no one else has bound: it can never move another system's host into a zone of its choosing. Its host keeps only bindings for hosts the plugin reached in the run, which only the host can know.
func (s *service) RecordZoneBindings(ctx context.Context, runID string, bindings []asset.ZoneBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	run, err := s.repo.GetByRunID(ctx, runID)
	if err != nil {
		return fmt.Errorf("getting run: %w", err)
	}
	community, err := s.communityPolicy(ctx, run, run.PipelineName, run.SourceName)
	if err != nil {
		return err
	}
	if community == nil {
		return s.assetService.UpsertZoneBindings(ctx, bindings, "discovered")
	}
	if err := community.requireCapability(pluginsdk.CapabilityZoneBindings, len(bindings)); err != nil {
		return err
	}
	cleaned := make([]asset.ZoneBinding, len(bindings))
	for i, b := range bindings {
		cleaned[i] = asset.ZoneBinding{Provider: safetext.Line(b.Provider), Host: safetext.Line(b.Host), Zone: safetext.Line(b.Zone)}
	}
	refused, err := s.assetService.UpsertOwnedZoneBindings(ctx, cleaned, community.source)
	if err != nil {
		return err
	}
	if len(refused) > 0 {
		hosts := make([]string, len(refused))
		for i, b := range refused {
			hosts[i] = b.Host
		}
		return fmt.Errorf("%w: community plugin %s may not change the zone of %s, which another source or an administrator bound", ErrCommunityNotAllowed, community.source, strings.Join(hosts, ", "))
	}
	return nil
}

// contribute records what a run says of an asset and returns the asset's id, which is another's when the asset was merged into that one since the run looked it up.
func (s *service) contribute(ctx context.Context, community *communityRun, assetID, assetMRN, writer, role string, fields asset.ContributionFields) (string, error) {
	_, err := s.assetService.Contribute(ctx, assetID, writer, role, fields, true)
	if !errors.Is(err, asset.ErrAssetNotFound) {
		return assetID, err
	}
	kept, lookup := s.assetService.GetByMRN(ctx, assetMRN)
	if lookup != nil || kept.ID == assetID {
		return assetID, err
	}
	if community != nil {
		if refusal := s.communityRefusal(ctx, community, kept.ID); refusal != "" {
			return assetID, errors.New(refusal)
		}
	}
	_, err = s.assetService.Contribute(ctx, kept.ID, writer, role, fields, true)
	return kept.ID, err
}
