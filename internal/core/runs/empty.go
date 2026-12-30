package runs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// maxNamedEmpty is how many of the containers found empty a run's warning names.
const maxNamedEmpty = 3

// maxNamedKinds is how many of the types found empty it names.
const maxNamedKinds = 10

type readInFullKey struct{}

// ReadInFull tells ProcessEntities that whatever the run doesn't send is really gone, apart from the parts it names as not read and a type of which it found none though there were several. A caller uses it for a plugin that says what it could not read. Without it a container the run found empty keeps what it held. A run that found no asset at all, or that only names what is closed, isn't believed even so: a login that lost every right looks the same, as many services hide what it may not see, while a real removal nearly always leaves a container behind.
func ReadInFull(ctx context.Context) context.Context {
	return context.WithValue(ctx, readInFullKey{}, true)
}

func isReadInFull(ctx context.Context) bool {
	full, _ := ctx.Value(readInFullKey{}).(bool)
	return full
}

type removeAllKey struct{}

// RemoveAll tells ProcessEntities to remove everything the run doesn't send, because somebody asked for that.
func RemoveAll(ctx context.Context) context.Context {
	return context.WithValue(ctx, removeAllKey{}, true)
}

func isRemoveAll(ctx context.Context) bool {
	all, _ := ctx.Value(removeAllKey{}).(bool)
	return all
}

// keepEmptied adds to what a run keeps the assets of every container it sent with nothing in it, though the runs before found something there, and all of them when it sent no asset at all. One that only names what is closed sent none: naming that doesn't prove that the rest was read, so just what is closed goes, with what only it held. Many plugins log a listing that failed and go on, so a login that lost a right or a source too slow to answer looks the same as one where everything was dropped, and what is removed doesn't come back with its history. What the pipeline's filter now leaves out goes as usual, and so does what was in a container somebody deleted in Marmot, which is how a person says that it is really gone. Whichever the plugin, it also keeps the assets of every type of which the run found none though there were several, since a login that lost the right to one kind of thing sees the rest as before. A run that sent nothing else either also keeps its links, documents and glossary terms. It reports whether it kept anything.
func (s *service) keepEmptied(ctx context.Context, run *plugin.Run, writer string, kept *keptParts, baseline, assetBaseline map[string]*plugin.RunCheckpoint, lineage []LineageInput, noOther, otherSystem bool, response *ProcessAssetsResponse) (*keptParts, bool, error) {
	if isRemoveAll(ctx) {
		return kept, false, nil
	}
	noAssets := !slices.ContainsFunc(response.Assets, func(a AssetResult) bool {
		// One that is unusable or was not written tells no more than none, nor does an addition to an asset that isn't there.
		return a.Status != StatusFailed && a.Status != StatusSkipped
	})
	// An addition that waits for its asset does show that the source could be read. The name of something closed does not, since a login may be left with just that.
	readInFull := isReadInFull(ctx) && slices.ContainsFunc(response.Assets, func(a AssetResult) bool { return a.Status != StatusFailed && !a.isClosed() })
	noAssets = noAssets && !readInFull
	if noAssets && otherSystem {
		// The baseline is the same person's from before this zone. With nothing found, nothing tells that this run reads the same system, and theirs stays with them anyway.
		return kept, false, nil
	}
	found, created, closed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	sent := map[string]bool{}
	for _, a := range response.Assets {
		if a.MRN == "" {
			continue
		}
		found[a.MRN] = true
		sent[a.MRN] = a.Status != StatusFailed
		created[a.MRN] = a.Status == StatusCreated
		// One the run named as closed was not found empty: it goes with what it held.
		if a.isClosed() {
			closed[a.MRN] = true
		}
	}
	nothing := noAssets && noOther
	inBaseline := func(m string) bool { cp := assetBaseline[m]; return cp != nil && cp.Operation != StatusDeleted }
	var missing []string
	for m := range assetBaseline {
		if inBaseline(m) && !found[m] && (kept == nil || !kept.assets[m]) {
			missing = append(missing, m)
		}
	}
	if len(missing) == 0 && !nothing {
		return kept, false, nil
	}
	slices.Sort(missing)
	kinds := map[string][]string{}
	if !noAssets && !otherSystem {
		kinds = kindsNotFound(missing, response.Assets)
	}
	if readInFull && len(kinds) == 0 {
		return kept, false, nil
	}

	k := kept
	if k == nil {
		k = &keptParts{assets: map[string]bool{}, under: map[string]bool{}, left: map[runLink]bool{}, places: map[string]bool{}}
	}
	links, err := s.baselineLinks(ctx, baseline, lineage, k)
	if err != nil {
		return nil, false, err
	}
	k.noteLeft(links, sent)
	children, holders, holds := map[string][]string{}, map[string][]string{}, map[string]bool{}
	for _, l := range slices.Concat(links.before, links.places) {
		if l.kind == containsEdge && !k.left[l] {
			children[l.source] = append(children[l.source], l.target)
			holders[l.target] = append(holders[l.target], l.source)
		}
	}
	for _, l := range links.now {
		if l.kind == containsEdge {
			holds[l.source] = true
		}
	}

	stored, err := s.assetService.GetByMRNs(ctx, missing)
	if err != nil {
		return nil, false, fmt.Errorf("reading the assets a run did not find: %w", err)
	}
	// deleted tells a container somebody deleted in Marmot since the last run, whether this run found it again or not.
	deleted := func(m string) bool {
		if found[m] {
			return created[m]
		}
		return stored[m] == nil
	}
	inFilter := namesInFilter(run.Config)
	added := 0
	var keptNow []string
	keep := func(roots []string) int {
		before, seen := added, map[string]bool{}
		for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
			m := queue[0]
			// What the run did find is judged by itself.
			if seen[m] || found[m] || inBaseline(m) && deleted(m) {
				continue
			}
			seen[m] = true
			// What isn't this pipeline's, such as a schema it only links to or one its filter leaves out by now, still tells what is below it.
			if inBaseline(m) && !k.assets[m] && inFilter(stored[m]) {
				k.assets[m] = true
				keptNow = append(keptNow, m)
				added++
			}
			queue = append(queue, children[m]...)
		}
		return added - before
	}

	var emptied []string
	if noAssets {
		// Below one that was deleted here or is closed nothing is kept, unless something else still holds it.
		cleared := map[string]bool{}
		gone := slices.DeleteFunc(slices.Clone(missing), func(m string) bool { return !deleted(m) })
		for _, m := range below(children, slices.AppendSeq(gone, maps.Keys(closed))) {
			cleared[m] = true
		}
		keep(slices.DeleteFunc(slices.Clone(missing), func(m string) bool { return cleared[m] }))
		k.closed = map[string]bool{}
		for _, m := range below(children, slices.Collect(maps.Keys(closed))) {
			k.closed[m] = !k.assets[m]
		}
	} else if !readInFull {
		empty := make([]string, 0, len(children))
		for holder := range children {
			if found[holder] && !closed[holder] && inBaseline(holder) && !holds[holder] && !deleted(holder) {
				empty = append(empty, holder)
			}
		}
		slices.Sort(empty)
		for _, holder := range empty {
			if keep(children[holder]) > 0 {
				emptied = append(emptied, holder)
			}
		}
	}
	fromEmptied := added
	lost := map[string]int{}
	if len(kinds) > 0 {
		changed, err := s.readOtherwise(ctx, run, assetBaseline, kinds)
		if err != nil {
			return nil, false, err
		}
		// What held something and is only remembered went in an earlier run, unless somebody else's asset still stands for it.
		var remembered []string
		for h := range children {
			if !found[h] && !inBaseline(h) {
				remembered = append(remembered, h)
			}
		}
		stands, err := s.assetService.GetByMRNs(ctx, remembered)
		if err != nil {
			return nil, false, fmt.Errorf("reading what held the assets a run did not find: %w", err)
		}
		// gone tells what a run is believed about, as far as it isn't of a kind that vanished whole.
		gone := func(m string) bool {
			if !inBaseline(m) {
				return closed[m] || !found[m] && stands[m] == nil
			}
			return closed[m] || deleted(m) || !found[m] && !k.assets[m] && (kinds[typeOf(m)] == nil || changed[m] || !inFilter(stored[m]))
		}
		unread := unreadOfKinds(kinds, holders, gone)
		for _, m := range unread {
			if !k.assets[m] {
				lost[stored[m].Type]++
			}
		}
		keep(unread)
	}
	others := 0
	if nothing {
		k.everything = true
		if others, err = s.countOthers(ctx, writer, baseline, k); err != nil {
			return nil, false, err
		}
		k.everything = others > 0
	}
	if added+others == 0 {
		return kept, false, nil
	}
	k.rememberPlaces(links, sent)
	if len(lost) == 0 || fromEmptied > 0 {
		response.Warnings = append(response.Warnings, emptiedWarning(fromEmptied, emptied))
	}
	if len(lost) > 0 {
		name := func(m string) string {
			if a := stored[m]; a != nil && a.Name != nil {
				return *a.Name
			}
			return ""
		}
		if err := s.recordKept(ctx, run, keptNow[fromEmptied:], name); err != nil {
			return nil, false, err
		}
		response.Warnings = append(response.Warnings, kindsWarning(lost, added-fromEmptied, run.ID))
	}
	log.Warn().Str("run_id", run.RunID).Str("pipeline", run.PipelineName).Int("kept", added).Strs("emptied", emptied).Interface("kinds", lost).Msg("Kept what a run found empty")
	return k, true, nil
}

// severalOfAKind is how many assets of a kind must be missing at once, with none found, before a run isn't believed. The last one of a kind is often deleted, and one alone can't be told from a lost right.
const severalOfAKind = 2

// kindsNotFound groups what a run didn't find by its type, for each type of which it found nothing and at least severalOfAKind are missing. What it only names as closed wasn't found.
func kindsNotFound(missing []string, results []AssetResult) map[string][]string {
	kinds := map[string][]string{}
	for _, m := range missing {
		kinds[typeOf(m)] = append(kinds[typeOf(m)], m)
	}
	for _, a := range results {
		if !a.isClosed() {
			delete(kinds, typeOf(a.MRN))
			// One that is unusable has no MRN, but shows all the same that its kind could be read.
			delete(kinds, mrn.Asset(a.Type, "", "").Type)
		}
	}
	maps.DeleteFunc(kinds, func(kind string, of []string) bool { return kind == "" || len(of) < severalOfAKind })
	return kinds
}

// readOtherwise tells of each asset whether somebody has changed what the pipeline reads since the run that last had it, such as by switching its kind off. Then it is missing because of that.
func (s *service) readOtherwise(ctx context.Context, run *plugin.Run, baseline map[string]*plugin.RunCheckpoint, kinds map[string][]string) (map[string]bool, error) {
	changed, byRun := map[string]bool{}, map[string]bool{}
	for _, of := range kinds {
		for _, m := range of {
			id := baseline[m].RunID
			is, known := byRun[id]
			if !known {
				before, err := s.repo.GetByRunID(ctx, id)
				if err != nil && !errors.Is(err, ErrNotFound) {
					return nil, fmt.Errorf("reading the settings of an earlier run: %w", err)
				}
				is = err == nil && plugin.ReadsOtherwise(run.SourceName, before.Config, run.Config)
				byRun[id] = is
			}
			changed[m] = is
		}
	}
	return changed, nil
}

// unreadOfKinds lists the assets of the kinds that vanished whole which nothing else explains. An asset goes with what held it: when every holder it had of one type is gone, as a machine is in both a node that is gone and a pool that is not. The last of a kind is gone as well, and may take others with it.
func unreadOfKinds(kinds, holders map[string][]string, gone func(string) bool) []string {
	explained := map[string]bool{}
	isGone := func(m string) bool { return explained[m] || gone(m) }
	wentWithHolder := func(m string) bool {
		stays := map[string]bool{}
		for _, h := range holders[m] {
			stays[typeOf(h)] = stays[typeOf(h)] || !isGone(h)
		}
		for _, some := range stays {
			if !some {
				return true
			}
		}
		return false
	}
	left := maps.Clone(kinds)
	for more := true; more; {
		more = false
		for kind, of := range left {
			unread := slices.DeleteFunc(slices.Clone(of), func(m string) bool {
				if isGone(m) || wentWithHolder(m) {
					explained[m], more = true, true
					return true
				}
				return false
			})
			if len(unread) < severalOfAKind {
				for _, m := range unread {
					explained[m], more = true, true
				}
				unread = nil
			}
			left[kind] = unread
		}
	}
	unread := slices.Concat(slices.Collect(maps.Values(left))...)
	slices.Sort(unread)
	return unread
}

// countOthers counts the links, documents and glossary terms the runs before this one sent and this one keeps.
func (s *service) countOthers(ctx context.Context, writer string, baseline map[string]*plugin.RunCheckpoint, kept *keptParts) (int, error) {
	n := 0
	for key, cp := range baseline {
		if cp.Operation != StatusDeleted && kept.keeps(cp, key) {
			n++
		}
	}
	if s.glossaryService == nil {
		return n, nil
	}
	terms, err := s.glossaryService.TermsByWriter(ctx, writer)
	if err != nil {
		return 0, fmt.Errorf("reading the glossary terms the pipeline sent before: %w", err)
	}
	return n + len(terms), nil
}

// namesInFilter reports of an asset whether the filter in a pipeline's config lets it through. Assets the filter leaves out never reach the server, so their absence says nothing about the source.
func namesInFilter(config plugin.RawPluginConfig) func(*asset.Asset) bool {
	base, err := plugin.UnmarshalPluginConfig[plugin.BaseConfig](config)
	if err != nil || base.Filter == nil {
		return func(*asset.Asset) bool { return true }
	}
	return func(a *asset.Asset) bool {
		return a.Name == nil || pluginsdk.ShouldIncludeResource(*a.Name, *base.Filter)
	}
}

// What the warnings of emptiedWarning start with, which is how a run of the CLI knows them in the server's answer.
const (
	foundNo      = "This run found no"
	nothingAtAll = foundNo + "thing at all"
)

// WithNothing puts what plugin.FoundNothing said of a run before the warnings it got, and reports whether the first now says that the run found nothing. What Marmot kept of the run says so already. filtered means that the pipeline's filter left every asset out: then the login is not to blame that no links were found, but if assets were kept that the filter lets through, the filter is not the cause.
func WithNothing(warnings []string, nothing string, filtered bool) ([]string, bool) {
	kept := slices.IndexFunc(warnings, func(w string) bool { return strings.HasPrefix(w, foundNo) })
	if kept >= 0 && filtered && nothing != "" && strings.HasPrefix(warnings[kept], nothingAtAll) {
		warnings, kept = slices.Delete(slices.Clone(warnings), kept, kept+1), -1
	}
	if kept >= 0 {
		said := warnings[kept]
		return slices.Insert(slices.Delete(slices.Clone(warnings), kept, kept+1), 0, said), true
	}
	if nothing == "" {
		return warnings, false
	}
	return slices.Insert(slices.Clone(warnings), 0, nothing), true
}

const noneOfType = foundNo + "ne of the assets of type "

func isKindsWarning(w string) bool { return strings.HasPrefix(w, noneOfType) }

// kindsWarning says of which kinds a run found nothing and what it kept, and how to say that they are really gone.
func kindsWarning(lost map[string]int, kept int, id string) string {
	kinds, of := make([]string, 0, len(lost)), 0
	for _, kind := range slices.Sorted(maps.Keys(lost)) {
		kinds = append(kinds, fmt.Sprintf("%s (%d)", kind, lost[kind]))
		of += lost[kind]
	}
	if more := len(kinds) - maxNamedKinds; more > 0 {
		kinds = append(kinds[:maxNamedKinds], fmt.Sprintf("%d more", more))
	}
	names := kinds[0]
	if last := len(kinds) - 1; last > 0 {
		names = strings.Join(kinds[:last], ", ") + " and " + kinds[last]
	}
	inside := ""
	if n := kept - of; n > 0 {
		inside = fmt.Sprintf(" and %d more that were in them", n)
	}
	return fmt.Sprintf(noneOfType+"%s it had before, so Marmot kept them%s: they couldn't be read, or are really gone. Check that the login may still list them. If they are really gone, remove them on the run's page or with: marmot runs remove-missing %s. If the pipeline shouldn't read them any more, leave them out in its settings", names, inside, id)
}

// emptiedWarning says what a run kept because it found nothing where there was something, and how to say that it is really gone.
func emptiedWarning(kept int, emptied []string) string {
	assets := fmt.Sprintf("%d assets", kept)
	switch {
	case kept == 0:
		return nothingAtAll + ", so Marmot kept the links, documents and glossary terms it had: they couldn't be read, or are really gone. Check that the login may still read them. If they are really gone, delete the pipeline together with its assets"
	case kept == 1:
		assets = "1 asset"
	}
	if len(emptied) == 0 {
		return fmt.Sprintf(foundNo+" assets, so Marmot kept the %s it had: they couldn't be read, or are really gone. Check that the login may still list them. If they are really gone, delete them in Marmot, or delete the pipeline together with its assets", assets)
	}
	names := strings.Join(emptied[:min(len(emptied), maxNamedEmpty)], ", ")
	if more := len(emptied) - maxNamedEmpty; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf(foundNo+"thing in %s, so Marmot kept the %s it had from there: they couldn't be read, or are really gone. Check that the login may still list them. If they are really gone, delete them in Marmot, or delete what held them to remove them all with the next run, which adds it again if it is still there", names, assets)
}
