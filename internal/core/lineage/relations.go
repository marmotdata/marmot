package lineage

import (
	"fmt"
	"slices"
	"strings"
)

// typeDirect is the type of an edge declared without one.
const typeDirect = "DIRECT"

// flows are the relations that say data goes from one asset to the other, those that say how before the one that doesn't.
var flows = []string{"FEEDS", "PRODUCES", "CONSUMES", "DEPENDS_ON", "VIEW_OF", "DLQ", typeDirect}

// unmoved are the relations along which nothing goes.
var unmoved = []string{"FOREIGN_KEY", "REFERENCES", "CONTAINS"}

// others are the relations that Marmot's own plugins send and that say neither.
var others = []string{"AGENT_LOOKUP", "CALLS", "CREATES", "DATA_QUERY", "DEPLOYS", "EXPOSES", "RUNS", "TRIGGERS", "USES"}

// known are the relations that Marmot knows.
var known = slices.Concat(flows, others, unmoved)

// maxOtherRelations is how many edges of types that Marmot doesn't know two assets may have. A type is whatever its sender writes, and every reader of the two goes through all of them.
const maxOtherRelations = 20

// ErrManyRelations says that two assets have as many edges of unknown types as they may.
var ErrManyRelations = fmt.Errorf("two assets can have at most %d links of types that Marmot doesn't know", maxOtherRelations)

func knownRelation(kind string) bool {
	return slices.Contains(known, kind)
}

// fits reports whether two assets with others edges of unknown types may have one more. A type that Marmot knows always fits, as does whatever a pipeline that it runs itself reads, so that nobody can crowd those out.
func fits(kind, sender string, others int) bool {
	return others < maxOtherRelations || knownRelation(kind) || strings.HasPrefix(sender, SentBySchedule)
}

// standing orders the edges between two assets, the one that says most of what goes between them first. What somebody declared comes before what was only observed.
func standing(e LineageEdge) int {
	is := Relation(e.Type)
	at := len(flows)
	if i := slices.Index(flows, is); i >= 0 {
		at = i
	} else if i := slices.Index(unmoved, is); i >= 0 {
		at = len(flows) + 1 + i
	}
	if e.Origin == "observed" {
		at += len(flows) + len(unmoved) + 1
	}
	return at
}

// flowFirst puts the edges between the same two assets in the order of their standing, in the places they have between them, for readers that take the first for the link.
func flowFirst(edges []LineageEdge) {
	at := map[[2]string][]int{}
	for i, e := range edges {
		k := [2]string{e.Source, e.Target}
		at[k] = append(at[k], i)
	}
	for _, places := range at {
		if len(places) == 1 {
			continue
		}
		between := make([]LineageEdge, len(places))
		for i, p := range places {
			between[i] = edges[p]
		}
		slices.SortStableFunc(between, func(a, b LineageEdge) int { return standing(a) - standing(b) })
		for i, p := range places {
			edges[p] = between[i]
		}
	}
}
