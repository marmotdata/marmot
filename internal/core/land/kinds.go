package land

import (
	"slices"
	"strings"
)

// wholes are the types whose contents are their parts, as panels are of a dashboard. A part lies in its whole and has no place of its own. A type is whatever its producer sends, so any other that contains something is a container.
var wholes = []string{"dashboard", "job", "pipeline", "table", "view", "workflow"}

// nesting are the types that hold others and are still things themselves, as a wiki page with pages below it is. What they hold lies where they lie.
var nesting = []string{"component", "document", "feature", "goal", "issue", "page"}

func isWhole(kind string) bool   { return slices.Contains(wholes, strings.ToLower(kind)) }
func isNesting(kind string) bool { return slices.Contains(nesting, strings.ToLower(kind)) }

const (
	contains = "CONTAINS"
	// installs is the relation from what installs to what it installs.
	installs = "DEPLOYS"
)

// Which end of a link names the other. An edge runs from source to target, a key's holder is its source and a reader is its target.
var (
	sourceNames = []string{"EXPOSES", "FOREIGN_KEY", "REFERENCES"}
	targetNames = []string{"CONSUMES", "DEPENDS_ON", "DIRECT", "DLQ", "FEEDS", "PRODUCES", "RUNS", "TRIGGERS", "USES", "VIEW_OF"}
)

// ordered are the types of Flux between which DEPENDS_ON says only what is installed first.
var ordered = []string{"HelmRelease", "Kustomization"}
