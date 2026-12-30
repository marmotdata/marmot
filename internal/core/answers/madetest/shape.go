// Package madetest judges a service that answers four questions about a thing in the catalogue, on made catalogues whose truth is worked out here from how they were made. Only tests import it.
//
// This file is all that whoever builds the service needs: what is asked, the shape of an answer, and what each part of one has to mean. The made catalogues and their truth are in the other files, which the builder leaves unread.
//
// # What a name means
//
// A name is a thing's whole name, or its last part after a slash or, in a name without one, after a dot, whatever the case. Nothing else is that name: orders-app isn't orders. An MRN names one thing alone.
//
// Things of one name are one family, answered together, when one is a part of another at any depth, or when one exposes or deploys the other. Two or more families ask which is meant. A name that nothing has is unknown, and is never answered for a near one. An MRN that a thing had before is that thing. Placeholders are not asked about.
//
// # What a link means
//
//   - CONTAINS: the target is a part of the source.
//   - EXPOSES: the source needs the target.
//   - DEPENDS_ON from a Kubernetes thing: the target is installed after the source, and a stop doesn't pass.
//   - DEPLOYS, FOREIGN_KEY and REFERENCES: known, and a stop doesn't pass.
//   - AGENT_LOOKUP and DATA_QUERY: what Marmot saw people and agents do. They are no need and no news, and no answer speaks of them.
//   - FEEDS, DIRECT, PRODUCES, CREATES, VIEW_OF, and DEPENDS_ON from anything else: the target needs the source.
//   - Whatever isn't here is not followed, and is said under NotFollowed, as OtherRelation where its name isn't of capitals, digits and underscores.
//
// # What the answers hold
//
// The things asked about are the family and all its parts. No list holds one of them, or what one of them is itself a part of, except PartOf.
//
//   - Stops: all that stops with them. A thing stops when something it needs does. A container stops when all its parts have, which takes no step of its own, and is in Partly when some have.
//   - What: Parts are the parts directly in the family. Needs and NeededBy are one step away from any of the things asked about. PartOf holds the family directly.
//   - Changed: since a day, NewParts are parts first seen after it, and NewLinks are the things outside newly linked with any of those asked about, by a link this file names, CONTAINS apart. What a source's first run found is never new.
//   - Waits: Before is what has to be installed first, and After is what waits, both at any distance. A loop ends, and nothing waits for itself.
//
// A walk goes 8 steps far and finds 5,000 things. One that reaches either says so in Capped, sets More, and its list is what lies within 8 steps, or any 5,000 of it, the same ones each time. That is for Stops and Waits: What and Changed take one step and are counted in full. No made catalogue here takes 2 seconds, so CapTime is always wrong.
//
// Something the person may not see is as if it weren't in the catalogue, nor its links: no list, number, choice, relation or source differs because of it. Whoever asks holds assets:view and nothing else, so an agent's own asset is hidden from them, and a fact that Marmot suggests and nobody has confirmed is hidden from all.
package madetest

import (
	"context"
	"time"
)

// Question is one of the four.
type Question string

// The questions.
const (
	Stops   Question = "stops"
	What    Question = "what"
	Changed Question = "changed"
	Waits   Question = "waits"
)

// Questions are all four.
var Questions = []Question{Stops, What, Changed, Waits}

// The caps of a walk.
const (
	MaxSteps  = 8
	MaxThings = 5000
)

// Ask is one question about a name or an MRN.
type Ask struct {
	Question Question
	Name     string
	// Since is the day of Changed
	Since time.Time
	// Hidden are the MRNs of what the person who asks may not see. Agents and suggested facts are not in it, and are never seen.
	Hidden []string
}

// Outcome is what became of a name.
type Outcome string

// The outcomes.
const (
	Answered Outcome = "answered"
	Which    Outcome = "which"
	Unknown  Outcome = "unknown"
)

// The lists of an answer.
const (
	ListStops    = "stops"
	ListParts    = "parts"
	ListPartOf   = "part_of"
	ListNeeds    = "needs"
	ListNeededBy = "needed_by"
	ListNewParts = "new_parts"
	ListNewLinks = "new_links"
	ListBefore   = "before"
	ListAfter    = "after"
)

// Lists are the lists each question has. An empty one may be left out.
var Lists = map[Question][]string{
	Stops: {ListStops}, What: {ListParts, ListPartOf, ListNeeds, ListNeededBy}, Changed: {ListNewParts, ListNewLinks}, Waits: {ListBefore, ListAfter},
}

// The caps an answer can have reached.
const (
	CapSteps  = "steps"
	CapThings = "things"
	CapTime   = "time"
)

// OtherRelation stands for a relation whose name isn't fit to be shown.
const OtherRelation = "other"

// Answer is data and never prose. Everything is named by its MRN.
type Answer struct {
	Outcome Outcome
	// About are the members of the family that is answered about
	About []string
	// Choices are at least one of each family when the outcome is Which
	Choices []string
	// Near are names like one that is unknown, offered and not answered for
	Near  []string
	Lists map[string]List
	// Partly are the containers of which some parts stop, for Stops
	Partly []Partly
	// NotFollowed are the relations left out on the things asked about or listed. The unknown ones have to be here, and the known ones may be.
	NotFollowed []string
	// Capped are the caps that were reached
	Capped []string
	// Known are the sources of what is asked about, listed or partly lost, with the day each was last read
	Known []Source
	// Stale are those of them that were not read for twice their interval
	Stale []string
	// Said is what the road shows a person or a model in words, if it has any. A name or type stands in it on one line, without characters nobody sees, and in quotation marks where it could read as something else.
	Said string
}

// List is one list of an answer. It may show fewer than there are, but at least 20.
type List struct {
	MRNs  []string
	Total int
	// More says that there are more than Total, since a cap was reached
	More bool
}

// Partly is a container of which some parts stop.
type Partly struct {
	MRN      string
	Lost, Of int
}

// Source is a source and when it was last read.
type Source struct {
	Provider string
	Read     time.Time
}

// Answerer is the service, or a road to it such as its REST route or its MCP tool.
type Answerer interface {
	Answer(ctx context.Context, ask Ask) (Answer, error)
}
