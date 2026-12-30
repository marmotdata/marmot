package madetest

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// place is where one thing is changed, written down by hand while the catalogue was made and from nothing the walker says. A word stands for the MRN that places gives it, and a list after a stroke is what may be there too.
type place struct{ installed, defined, written string }

var places = map[string]string{
	"apps": "kustomization/kubernetes/yard.flux.apps", "base": "kustomization/kubernetes/yard.flux.base", "hither": "kustomization/kubernetes/yard.flux.hither", "thither": "kustomization/kubernetes/yard.flux.thither",
	"front": "helmrelease/kubernetes/yard.flux.front", "capstan-a": "helmrelease/kubernetes/yard.flux.capstan-a", "rudder-chart": "helmrelease/kubernetes/yard.flux.rudder-chart", "tackle-k": "kustomization/kubernetes/yard.flux.tackle", "tackle-r": "helmrelease/kubernetes/yard.flux.tackle",
	"capstan-b": "application/argo-cd/capstan-b", "bollard-app": "application/argo-cd/bollard-app", "keel-app": "application/argo-cd/keel-app", "shroud": "application/argo-cd/shroud", "mist-app": "application/argo-cd/mist-app", "fog-app": "application/argo-cd/fog-app",
	"rigging": "gitrepository/kubernetes/yard.flux.rigging", "spars": "gitrepository/kubernetes/yard.flux.spars", "deploy": "repository/github/anchor.deploy", "legacy": "repository/github/anchor.legacy", "plans": "repository/github/anchor.secret-plans",
	"dredge": "job/dbt/dredge", "night-tide": "job/dbt/night-tide", "silt": "model/dbt/marts.silt", "load": "task/airflow/haul.load", "lantern": "deployment/kubernetes/yard.app.lantern", "stamp": "job/kubernetes/yard.app.stamp",
}

func mrnsOf(words string) set {
	out := set{}
	for _, w := range strings.Fields(words) {
		if places[w] == "" {
			panic("no place is called " + w)
		}
		out["mrn://asset/"+places[w]] = true
	}
	return out
}

var changedByHand = []struct {
	name string
	all  place
	// partly is for who may not see all, where it differs
	partly *place
}{
	{"lantern", place{"front | apps", "rigging", ""}, nil},
	{"lantern-7f", place{"front | apps", "rigging", ""}, nil},
	{"gateway", place{}, nil},
	{"front", place{"apps", "rigging", ""}, nil},
	{"apps", place{"", "| rigging", ""}, nil},
	{"stray", place{}, nil},
	{"mrn://asset/namespace/kubernetes/yard.app", place{"base | front apps capstan-a capstan-b tackle-r tackle-k bollard-app hither thither keel-app rudder-chart shroud mist-app fog-app", "spars | rigging deploy legacy plans", ""},
		&place{"base | front apps capstan-a capstan-b tackle-r tackle-k bollard-app hither thither keel-app rudder-chart mist-app fog-app", "spars | rigging deploy legacy", ""}},
	{"tackle", place{"", "rigging", ""}, nil},
	{"mrn://asset/deployment/kubernetes/yard.app.tackle", place{"tackle-r | tackle-k", "rigging", ""}, nil},
	{"capstan", place{"capstan-a capstan-b | apps", "deploy | rigging", ""}, nil},
	{"capstan-a", place{"apps", "rigging", ""}, nil},
	{"capstan-b", place{"", "| deploy", ""}, nil},
	{"bollard", place{"bollard-app", "", ""}, nil},
	{"bollard-app", place{}, nil},
	{"winch", place{"hither | thither", "spars", ""}, nil},
	{"hither", place{"thither", "spars", ""}, nil},
	{"thither", place{"hither", "spars", ""}, nil},
	{"keel", place{"keel-app | apps", "legacy | rigging", ""}, nil},
	{"keel-app", place{"apps", "rigging | legacy", ""}, nil},
	{"rudder", place{"rudder-chart", "", ""}, nil},
	{"rudder-chart", place{}, nil},
	{"idle", place{}, nil},
	{"veil", place{"shroud", "deploy", ""}, &place{}},
	{"mist", place{"mist-app", "plans", ""}, &place{"mist-app", "", ""}},
	{"fog", place{"fog-app | apps", "plans | rigging", ""}, &place{"fog-app | apps", "rigging", ""}},
	{"mist-app", place{"", "| plans", ""}, &place{}},
	{"fog-app", place{"apps", "rigging | plans", ""}, &place{"apps", "rigging", ""}},
	{"anchor/deploy", place{}, nil},
	{"rigging", place{}, nil},
	{"charts", place{}, nil},
	{"marts.silt", place{"", "", "dredge"}, nil},
	{"silt_copy", place{"", "", "silt"}, nil},
	{"ebb", place{"", "", "dredge night-tide"}, &place{"", "", "dredge"}},
	{"silt_raw", place{"", "", "| load"}, nil},
	{"silt_view", place{}, nil},
	{"haul", place{}, nil},
	{"soundings", place{"", "", "lantern"}, nil},
	{"stillwater", place{}, nil},
	{"settings", place{"front | apps", "rigging", "| stamp"}, nil},
	{"dredge", place{}, nil},
}

func TestWhereThingsAreChangedByHand(t *testing.T) {
	c := Moorings(noon)
	for _, one := range changedByHand {
		for _, hidden := range [][]string{nil, c.Hidden} {
			want := one.all
			if hidden != nil && one.partly != nil {
				want = *one.partly
			}
			got := c.truth(Ask{Question: Changed, Name: one.name, Hidden: hidden})
			require.Equal(t, Answered, got.outcome, one.name)
			for list, words := range map[string]string{ListInstalledBy: want.installed, ListDefinedIn: want.defined, ListWrittenBy: want.written} {
				must, may, _ := strings.Cut(words, "|")
				assert.Equal(t, mrnsOf(must), got.lists[list], "%s: %s", one.name, list)
				for m := range got.maybe[list] {
					assert.True(t, mrnsOf(must + " " + may)[m], "%s: %s may hold %s", one.name, list, m)
				}
				for m := range mrnsOf(may) {
					assert.True(t, got.maybe[list][m], "%s: %s may not hold %s", one.name, list, m)
				}
			}
		}
	}
	// So that nothing made for this question goes without a line by hand
	for _, x := range c.Things {
		if slices.Contains([]string{"Deployment", "Pod", "HelmRelease", "Application", "Model", "Topic", "ConfigMap"}, x.Type) && !slices.Contains(c.Hidden, x.MRN) {
			assert.True(t, slices.ContainsFunc(changedByHand, func(h struct {
				name   string
				all    place
				partly *place
			}) bool {
				return called(x, h.name) || x.MRN == h.name
			}), x.Name)
		}
	}
}
