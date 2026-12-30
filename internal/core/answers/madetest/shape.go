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
//   - AGENT_LOOKUP and DATA_QUERY: what Marmot saw people and agents do. They are no need, and no answer speaks of them but What, in Agents.
//   - FEEDS, DIRECT, PRODUCES, CREATES, VIEW_OF, and DEPENDS_ON from anything else: the target needs the source.
//   - Whatever isn't here is not followed, and is said under NotFollowed, as OtherRelation where its name isn't of capitals, digits and underscores.
//
// # What the answers hold
//
// The things asked about are the family and all its parts. No list holds one of them, or what one of them is itself a part of, except PartOf.
//
//   - Stops: all that stops with them. A thing stops when something it needs does. A container stops when all its parts have, which takes no step of its own, and is in Partly when some have.
//   - What: Parts are the parts directly in the family. Needs and NeededBy are one step away from any of the things asked about. PartOf holds the family directly.
//   - Changed: where they are changed, for which see below. All its lists empty says that it isn't known, which is right where it isn't.
//   - Waits: Before is what has to be installed first, and After is what waits, both at any distance. A loop ends, and nothing waits for itself.
//
// A walk goes 8 steps far and finds 5,000 things. One that reaches either says so in Capped, sets More, and its list is what lies within 8 steps, or any 5,000 of it, the same ones each time. That is for Stops and Waits: What and Changed are counted in full, and what installs what is followed to its end. No made catalogue here takes 2 seconds, so CapTime is always wrong.
//
// Something the person may not see is as if it weren't in the catalogue, nor its links: no list, number, choice, relation or source differs because of it. A fact that Marmot suggests and nobody has confirmed is hidden from all.
//
// # Where a thing is changed
//
// This goes by links alone. What an asset's metadata says of others, such as who manages it or a repository's address, belongs in no answer, since nobody has asked whether the person may see those.
//
//   - InstalledBy: what DEPLOYS the family. What installs those in turn may be there too, and so may what installs a part of the family.
//   - A Pod is installed with what CONTAINS it, unless something installs it by itself. What is in a namespace isn't installed with the namespace, and what stands in front of a thing isn't installed with it.
//   - DefinedIn: the things of type Repository or GitRepository that FEED what installs the family, a member that installs another included. Where none does, those of what installs that, and so on up. Those further up than the first may be there too, and so may one that feeds a member itself. A chart's or an image's repository is no place where anybody changes this.
//   - WrittenBy: what PRODUCES or CREATES the family, which may be left out where something installs it. What writes a part of the family may be there too. What only FEEDS it may be there if it runs, as a Task or Deployment does, and never if it holds data, as a table, view, model or topic does.
//   - Addresses: that of each repository in DefinedIn that has one, which is the url in its metadata without user, password, query and fragment. Not for visitors. One of a repository that is asked about may be there too.
//   - Pipelines: names of Marmot's own pipelines that read the family, which may be there for whoever holds ingestion:view, and never for visitors.
//
// # Who asks
//
// Services.Principal gives each of them as Marmot knows them.
//
//   - Reader, and nobody named: a service account with assets:view alone.
//   - Member: a user with the default role "user", which also holds tasks:view and ingestion:view.
//   - Visitor: nobody signed in, with that role. The same as Member, without Addresses and Pipelines.
//   - Channel: a Member who asks in a channel whose audience holds assets:view alone, so the same as Reader.
//   - Admin: may do everything. Suggested facts are hidden from them too.
//   - Keeper: a key with ingestion:manage alone. Every answer is Refused, or Unknown, with nothing else in it, and is the same whatever is asked about.
//
// Who holds tasks:view sees agents' own assets, and What may tell them in Agents who looked the things asked about up. That somebody queried a thing is told to nobody.
//
// Somebody who may not see everything, by Hidden or by Part, has NotAll on every answer and on every question which, whether or not anything was left out. For them it stands in place of Capped, which stays empty, and More may be left out. Nobody else has it.
//
// # Text that others wrote
//
// A name, a type, a source and a pipeline's name can be anything. In Said each stands on one line, without characters nobody sees, in quotation marks that nothing in it can close. In Near, Pipelines and Addresses they stand on one line without those characters. More than 100 characters may be cut to no fewer than that. A relation that isn't of capitals, digits and underscores is never shown at all.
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
	Viewer   Viewer
	// Hidden are the MRNs of what the person who asks may not see. Agents and suggested facts are not in it, since who sees those is a matter of Viewer.
	Hidden []string
	// Part says that the person may not see everything though nothing here is hidden from them
	Part bool
}

// Viewer is a kind of person who asks.
type Viewer string

// The viewers.
const (
	Reader  Viewer = ""
	Member  Viewer = "member"
	Visitor Viewer = "visitor"
	Channel Viewer = "channel"
	Admin   Viewer = "admin"
	Keeper  Viewer = "keeper"
)

// Viewers are all kinds.
var Viewers = []Viewer{Reader, Member, Visitor, Channel, Admin, Keeper}

// Outcome is what became of a name.
type Outcome string

// The outcomes.
const (
	Answered Outcome = "answered"
	Which    Outcome = "which"
	Unknown  Outcome = "unknown"
	// Refused is for a Keeper alone, where a road refuses before it looks
	Refused Outcome = "refused"
)

// The lists of an answer.
const (
	ListStops       = "stops"
	ListParts       = "parts"
	ListPartOf      = "part_of"
	ListNeeds       = "needs"
	ListNeededBy    = "needed_by"
	ListAgents      = "agents"
	ListInstalledBy = "installed_by"
	ListDefinedIn   = "defined_in"
	ListWrittenBy   = "written_by"
	ListBefore      = "before"
	ListAfter       = "after"
)

// Lists are the lists each question has. An empty one may be left out, and so may ListAgents.
var Lists = map[Question][]string{
	Stops: {ListStops}, What: {ListParts, ListPartOf, ListNeeds, ListNeededBy, ListAgents}, Changed: {ListInstalledBy, ListDefinedIn, ListWrittenBy}, Waits: {ListBefore, ListAfter},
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
	// Known are the sources of what is asked about, listed or partly lost, with the day each was last read. Marmot itself, for an agent, may be left out.
	Known []Source
	// Stale are those of them that were not read for twice their interval
	Stale []string
	// Addresses are those of repositories, by MRN, for Changed
	Addresses map[string]string
	// Pipelines are Marmot's own that read what is asked about, for Changed
	Pipelines []string
	// NotAll is the constant line that this counts what the person may see and what could be read in time
	NotAll bool
	// Said is what the road shows a person or a model in words, if it has any.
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
