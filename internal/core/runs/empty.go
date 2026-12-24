package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxNamedEmpty is how many of the containers found empty a run's warning names.
const maxNamedEmpty = 3

type readInFullKey struct{}

// ReadInFull tells ProcessEntities that whatever the run doesn't send is really gone, apart from the parts it names as not read. A caller uses it for a plugin that says what it could not read, and to remove everything on purpose. Without it a container the run found empty keeps what it held.
func ReadInFull(ctx context.Context) context.Context {
	return context.WithValue(ctx, readInFullKey{}, true)
}

func isReadInFull(ctx context.Context) bool {
	full, _ := ctx.Value(readInFullKey{}).(bool)
	return full
}

// keepEmptied adds to what a run keeps the assets of every container it sent with nothing in it, though the runs before found something there, and all of them when it sent no asset at all. Many plugins log a listing that failed and go on, so a login that lost a right or a source too slow to answer looks the same as one where everything was dropped, and what is removed doesn't come back with its history. What the pipeline's filter now leaves out goes as usual, and so does what was in a container somebody deleted in Marmot, which is how a person says that it is really gone. It reports how many assets it added.
func (s *service) keepEmptied(ctx context.Context, run *plugin.Run, kept *keptParts, baseline, assetBaseline map[string]*plugin.RunCheckpoint, lineage []LineageInput, response *ProcessAssetsResponse) (*keptParts, int, error) {
	if isReadInFull(ctx) {
		return kept, 0, nil
	}
	found, created := map[string]bool{}, map[string]bool{}
	sent := map[string]bool{}
	for _, a := range response.Assets {
		if a.MRN == "" {
			continue
		}
		found[a.MRN] = true
		sent[a.MRN] = a.Status != StatusFailed
		created[a.MRN] = a.Status == StatusCreated
	}
	inBaseline := func(m string) bool { cp := assetBaseline[m]; return cp != nil && cp.Operation != StatusDeleted }
	var missing []string
	for m := range assetBaseline {
		if inBaseline(m) && !found[m] && (kept == nil || !kept.assets[m]) {
			missing = append(missing, m)
		}
	}
	if len(missing) == 0 {
		return kept, 0, nil
	}
	slices.Sort(missing)

	k := kept
	if k == nil {
		k = &keptParts{assets: map[string]bool{}, under: map[string]bool{}, left: map[runLink]bool{}, places: map[string]bool{}}
	}
	links, err := s.baselineLinks(ctx, baseline, lineage, k)
	if err != nil {
		return nil, 0, err
	}
	children, holds := map[string][]string{}, map[string]bool{}
	for _, l := range slices.Concat(links.before, links.places) {
		if l.kind == containsEdge && !k.left[l] {
			children[l.source] = append(children[l.source], l.target)
		}
	}
	for _, l := range links.now {
		if l.kind == containsEdge {
			holds[l.source] = true
		}
	}

	stored, err := s.assetService.GetByMRNs(ctx, missing)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the assets a run did not find: %w", err)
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
	keep := func(roots []string) int {
		before, seen := added, map[string]bool{}
		for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
			m := queue[0]
			// What the run did find is judged by itself.
			if seen[m] || found[m] || !inBaseline(m) || deleted(m) {
				continue
			}
			seen[m] = true
			if !k.assets[m] && inFilter(stored[m]) {
				k.assets[m] = true
				added++
			}
			queue = append(queue, children[m]...)
		}
		return added - before
	}

	var emptied []string
	if len(response.Assets) == 0 {
		// Below one that was deleted here nothing is kept, unless something else still holds it.
		cleared := map[string]bool{}
		for _, m := range below(children, slices.DeleteFunc(slices.Clone(missing), func(m string) bool { return !deleted(m) })) {
			cleared[m] = true
		}
		keep(slices.DeleteFunc(slices.Clone(missing), func(m string) bool { return cleared[m] }))
	} else {
		holders := make([]string, 0, len(children))
		for holder := range children {
			if found[holder] && inBaseline(holder) && !holds[holder] && !deleted(holder) {
				holders = append(holders, holder)
			}
		}
		slices.Sort(holders)
		for _, holder := range holders {
			if keep(children[holder]) > 0 {
				emptied = append(emptied, holder)
			}
		}
	}
	if added == 0 {
		return kept, 0, nil
	}
	k.rememberPlaces(links, sent)
	response.Warnings = append(response.Warnings, emptiedWarning(added, emptied))
	log.Warn().Str("run_id", run.RunID).Str("pipeline", run.PipelineName).Int("kept", added).Strs("emptied", emptied).Msg("Kept assets of containers a run found empty")
	return k, added, nil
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

// emptiedWarning says what a run kept because it found nothing where there was something, and how to say that it is really gone.
func emptiedWarning(kept int, emptied []string) string {
	assets := fmt.Sprintf("%d assets", kept)
	if kept == 1 {
		assets = "1 asset"
	}
	if len(emptied) == 0 {
		return fmt.Sprintf("This run found nothing at all, so Marmot kept the %s it had: they couldn't be read, or are really gone. Check that the login may still list them. If they are really gone, delete them in Marmot, or delete the pipeline together with its assets", assets)
	}
	names := strings.Join(emptied[:min(len(emptied), maxNamedEmpty)], ", ")
	if more := len(emptied) - maxNamedEmpty; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("This run found nothing in %s, so Marmot kept the %s it had from there: they couldn't be read, or are really gone. Check that the login may still list them. If they are really gone, delete what held them in Marmot: the next run removes them, and adds it again if it is still there", names, assets)
}
