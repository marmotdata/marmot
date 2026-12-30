package answers

import (
	"slices"
	"strings"
)

// Stop is what a link says of the thing at one end when the one at the other stops.
type Stop int

const (
	// NoStop is of a link whose ends go on without one another, and of a relation that isn't known.
	NoStop Stop = iota
	StopsTarget
	StopsSource
	// StopsSourceWithAll stops the source once all of its targets have.
	StopsSourceWithAll
	// StopsPart is of a target that is a part of the source. It stops with it, and the source once all its parts have.
	StopsPart
	// InstallsTarget is of a source that put the target there, or that it was installed from. What runs goes on without it.
	InstallsTarget
	// InstallsFirst is of a target that is installed after the source.
	InstallsFirst
	// OnlyLooked is of somebody who looked at a thing.
	OnlyLooked
)

// StopOf returns what a link of a relation between things of two types says, for those who count what rests on a thing by the same list that an answer goes by.
func StopOf(relation, sourceType string, sourceProviders []string, targetType string) Stop {
	if k := key(relation); k == agentLookup || k == dataQuery {
		return OnlyLooked
	}
	switch meaningOf(relation, node{kind: sourceType, providers: sourceProviders}, node{kind: targetType}) {
	case targetNeeds:
		return StopsTarget
	case sourceNeeds:
		return StopsSource
	case sourceNeedsAll:
		return StopsSourceWithAll
	case contains:
		return StopsPart
	case installs, origin:
		return InstallsTarget
	case waits:
		return InstallsFirst
	}
	return NoStop
}

// ShowsParts reports whether a thing of a type shows each of its parts by itself, so that one of them stops without the others.
func ShowsParts(kind string) bool {
	return slices.ContainsFunc(boards, func(b string) bool { return strings.EqualFold(b, kind) })
}
