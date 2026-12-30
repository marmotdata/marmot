package mcp

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// LinkReader reads the links between assets of different sources that somebody may see.
type LinkReader interface {
	Of(ctx context.Context, viewer auth.Principal, assetID string) (*assetlinks.Links, error)
}

// LineageReader reads the lineage around an asset with the links between sources in it.
type LineageReader interface {
	Around(ctx context.Context, viewer auth.Principal, assetID string, depth int, direction string) (*lineage.LineageResponse, error)
}

// WithLineage has every tool that tells of lineage read it with the links between sources in it.
func (s *Server) WithLineage(around LineageReader) *Server {
	s.around = around
	return s
}

func (tc *ToolContext) lineageAround(ctx context.Context, assetID string, depth int, direction string) (*lineage.LineageResponse, error) {
	if tc.around != nil {
		return tc.around.Around(ctx, tc.principal, assetID, depth, direction)
	}
	return tc.lineageService.GetAssetLineage(ctx, assetID, depth, direction)
}

// WithSight sets which assets each caller may view. Without it whoever may view assets may view them all.
func (s *Server) WithSight(sight func(auth.Principal) tablefacts.Sees) *Server {
	s.sight = sight
	return s
}

// WithLinks adds the links between assets of different sources to the card of an asset.
func (s *Server) WithLinks(links LinkReader) *Server {
	s.links = links
	return s
}

// linkWords say how the asset of a card relates to another, first where it is the one that points and then where it answers.
var linkWords = map[pluginsdk.Relation][2]string{
	pluginsdk.RelationServedBy:     {"It is served by %s", "It serves %s"},
	pluginsdk.RelationWatches:      {"It watches %s", "It is watched by %s"},
	pluginsdk.RelationDeployedFrom: {"It is deployed from %s", "%s is deployed from it"},
	pluginsdk.RelationRuns:         {"It runs %s", "It is run by %s"},
	pluginsdk.RelationBuiltFrom:    {"It is built from %s", "%s is built from it"},
	pluginsdk.RelationReachedAt:    {"It is reached at %s", "%s is reached at it"},
	pluginsdk.RelationSameAs:       {"It is the same thing as %s", "It is the same thing as %s"},
	pluginsdk.RelationStoredOn:     {"It is stored on %s", "%s is stored on it"},
	pluginsdk.RelationLinksTo:      {"It links to %s", "%s links to it"},
}

// evidenceWords say where the one that points names the other.
var evidenceWords = map[pluginsdk.Evidence]string{
	pluginsdk.EvidenceAddress:   "the address it uses",
	pluginsdk.EvidenceSetting:   "a setting",
	pluginsdk.EvidenceQuery:     "a query it runs",
	pluginsdk.EvidenceInventory: "its list of what it deployed",
	pluginsdk.EvidenceRecord:    "its registry's record",
	pluginsdk.EvidenceLabel:     "a label",
	pluginsdk.EvidenceContents:  "what is stored there",
}

// linkSection says what an asset is linked to in other sources, in sentences of the server's own with everything a source wrote in quotes.
func (tc *ToolContext) linkSection(ctx context.Context, a *asset.Asset) string {
	if tc.links == nil {
		return ""
	}
	links, err := tc.links.Of(ctx, tc.principal, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset", a.ID).Msg("Could not read the links of an asset")
		return ""
	}
	var b strings.Builder
	for _, l := range links.Links {
		words, ok := linkWords[pluginsdk.Relation(l.Relation)]
		if !ok {
			continue
		}
		way, who := words[0], "It"
		if !l.Outgoing {
			way, who = words[1], "The other"
		}
		fmt.Fprintf(&b, "\n- "+way, fmt.Sprintf("%s (%s in %s, MRN %s)", named(l.Asset.Name), named(l.Asset.Type), named(strings.Join(l.Asset.Providers, ", ")), named(l.Asset.MRN)))
		if by, ok := evidenceWords[pluginsdk.Evidence(l.Evidence)]; ok {
			fmt.Fprintf(&b, ". %s says so in %s", who, by)
			if l.Identifier != "" {
				b.WriteString(", " + named(l.Identifier))
			}
		}
		fmt.Fprintf(&b, ". Last read %s.", l.SeenAt.UTC().Format("2 January 2006"))
	}
	if more := links.Total - len(links.Links); more > 0 {
		fmt.Fprintf(&b, "\n%d more not shown.", more)
	}
	b.WriteString(doubtLines(links, a))
	if b.Len() == 0 {
		return ""
	}
	return "\n\n## Linked in other sources (exact matches only)" + b.String()
}

// doubtLines say what an asset isn't linked to as it can't be told what it means, each on a line of its own.
func doubtLines(links *assetlinks.Links, a *asset.Asset) string {
	var b strings.Builder
	for _, d := range links.Doubts {
		var names []string
		for _, answer := range d.Answers {
			names = append(names, named(answer.Asset.Name))
		}
		if len(d.Unnamed) > 0 {
			var pipelines []string
			for _, p := range d.Unnamed {
				pipelines = append(pipelines, named(p.Name))
			}
			fmt.Fprintf(&b, "\n- Not linked: the pipelines %s found different things called %s, so Marmot can't tell which one %s means. Each needs a name of its own for what it reads, such as its cluster's.", strings.Join(pipelines, " and "), named(cmp.Or(d.Thing, deref(a.Name))), named(d.Identifier))
			continue
		}
		if d.SharedMRN {
			fmt.Fprintf(&b, "\n- Not linked: one pipeline found two things called %s, so Marmot can't tell which one %s means.", named(cmp.Or(d.Thing, deref(a.Name))), named(d.Identifier))
			continue
		}
		fmt.Fprintf(&b, "\n- Not linked: %s answer to %s, so which one is meant can't be told.", strings.Join(names, " and "), named(d.Identifier))
	}
	if len(links.Places) > 0 && links.Said == nil && links.Found == nil {
		b.WriteString("\n- Not placed: it uses an address that only means something inside one network, and nothing shows where its source runs. Somebody who manages pipelines can say so on its page.")
	}
	return b.String()
}

// doubtsOf is doubtLines for lineage, whose links are in it already.
func (tc *ToolContext) doubtsOf(ctx context.Context, a *asset.Asset) string {
	if tc.links == nil {
		return ""
	}
	links, err := tc.links.Of(ctx, tc.principal, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset", a.ID).Msg("Could not read the links of an asset")
		return ""
	}
	if lines := doubtLines(links, a); lines != "" {
		return "\n\nNOT LINKED, as which one is meant can't be told:" + lines
	}
	return ""
}

// shorterLinks leaves out the last lines of the links section until it is less by over characters.
func shorterLinks(section string, over int) string {
	const rest = "\nThe other links don't fit here. They are on the asset's page."
	lines := strings.Split(section, "\n")
	for over += len(rest); over > 0 && len(lines) > 0; lines = lines[:len(lines)-1] {
		over -= utf8.RuneCountInString(lines[len(lines)-1]) + 1
	}
	return strings.Join(lines, "\n") + rest
}
