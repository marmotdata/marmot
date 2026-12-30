package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Identifiers keeps what the assets of runs answer to and point at.
type Identifiers interface {
	// Record keeps what a run says in place of what the same writer said before, and returns how many identifiers were too many.
	Record(ctx context.Context, run assetlinks.Run) (int, error)
}

// SetIdentifiers sets where what assets answer to and point at is kept.
func (s *service) SetIdentifiers(identifiers Identifiers) {
	s.identifiers = identifiers
}

// sender is who brings a run's entities. Nothing in a batch can say so, since whoever sends it could then say anything.
type sender struct {
	here    bool
	owner   string
	reached []pluginsdk.Identifier
}

type senderKey struct{}

// executedHere marks the entities of a run this server executed, which reached its source at these addresses.
func executedHere(ctx context.Context, reached []pluginsdk.Identifier) context.Context {
	return context.WithValue(ctx, senderKey{}, sender{here: true, reached: reached})
}

// SentBy marks the entities of a run that were sent to the server, by the owner of the runs the sender starts, and the addresses they say the run reached its source at.
func SentBy(ctx context.Context, owner string, reached []pluginsdk.Identifier) context.Context {
	return context.WithValue(ctx, senderKey{}, sender{owner: owner, reached: reached})
}

// saidTogether is what a run says of each MRN. Two things of a source can have the same one, such as service c in namespace a-b and service b-c in namespace a, and then nobody can tell which of them an identifier means.
func saidTogether(assets []CreateAssetInput, identities []assetIdentity) map[string]assetlinks.Said {
	together, first := make(map[string]assetlinks.Said, len(assets)), make(map[string]CreateAssetInput, len(assets))
	for i, a := range assets {
		if a.AttachOnly && a.Name == "" {
			continue
		}
		mrn := identities[i].mrn
		one, twice := first[mrn]
		if !twice {
			first[mrn], together[mrn] = a, assetlinks.Said{AnswersTo: a.AnswersTo, PointsAt: a.PointsAt}
			continue
		}
		says := together[mrn]
		says.Shared = says.Shared || one.Name != a.Name || !slices.Equal(one.AnswersTo, a.AnswersTo) || !slices.Equal(one.PointsAt, a.PointsAt)
		says.AnswersTo, says.PointsAt = slices.Concat(says.AnswersTo, a.AnswersTo), slices.Concat(says.PointsAt, a.PointsAt)
		together[mrn] = says
	}
	return together
}

// silentParts are the assets that name a part the run couldn't read and were sent without a word of what they answer to or point at. That says they are there, and not that they name nothing any more. silent has the assets sent like that, by their MRN.
func silentParts(kept *keptParts, silent map[string]string) map[string]bool {
	parts := map[string]bool{}
	if kept != nil {
		for m := range kept.under {
			if id := silent[m]; id != "" {
				parts[id] = true
			}
		}
	}
	return parts
}

// recordIdentifiers keeps what the assets a run wrote answer to and point at. That is only taken from the server itself and from whoever started the run, whose name it is under. What the run is told is the same whether or not anything it names is in the catalog.
func (s *service) recordIdentifiers(ctx context.Context, run *plugin.Run, writer string, community *communityRun, said []assetlinks.Said, response *ProcessAssetsResponse) {
	if s.identifiers == nil {
		return
	}
	from, _ := ctx.Value(senderKey{}).(sender)
	if !from.here && (from.owner == "" || run.Owner != from.owner && !strings.HasPrefix(run.Owner, from.owner+"/")) {
		if slices.ContainsFunc(said, func(a assetlinks.Said) bool { return len(a.AnswersTo)+len(a.PointsAt) > 0 }) {
			response.Warnings = append(response.Warnings, "What the assets of this run answer to and point at was left out, since somebody else started the run.")
		}
		return
	}
	record := assetlinks.Run{Writer: writer, Standing: assetlinks.Pushed, Here: from.here, ReachedAt: from.reached, Assets: said}
	if from.here {
		record.Standing = assetlinks.RanHere
	}
	if community != nil {
		record.Standing, record.Plugin = assetlinks.Community, community.source
	}
	dropped, err := s.identifiers.Record(context.WithoutCancel(ctx), record)
	if err != nil {
		log.Error().Err(err).Str("writer", writer).Msg("Failed to record what a run's assets answer to")
		response.Warnings = append(response.Warnings, "What the assets of this run answer to and point at could not be stored. The next run tries again.")
		return
	}
	shared := map[string]bool{}
	for _, a := range said {
		if a.Shared && len(a.AnswersTo)+len(a.PointsAt) > 0 {
			shared[a.AssetID] = true
		}
	}
	if len(shared) > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("Some assets of this run stand for two things with the same MRN, so they are linked to nothing: %d in all.", len(shared)))
	}
	if dropped > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("Some assets answer to or point at more than %d things, or are sent by more than %d pipelines of one account. The rest was left out: %d in all.", assetlinks.MaxPerAsset, assetlinks.MaxPipelines, dropped))
	}
}
