package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// dependsOn is what the card says of a target one asset of this name depends on.
func dependsOn(t *testing.T, names ...string) string {
	t.Helper()
	p := &Proposal{Status: StatusPending, Path: PathDirect, TargetMRN: "a"}
	d := &Dependents{Count: len(names)}
	for _, n := range names {
		d.Assets = append(d.Assets, CardAsset{Name: cleanLine(n, 255)})
	}
	return factOf(t, &Card{Dependents: d}, p, "Depends on it")
}

// A word that answers the question by itself reads as Marmot's answer, and a character that shows as blank reads as a space.
func TestTesterANameWithoutASpaceIsNotReadAsNone(t *testing.T) {
	for name, asset := range map[string]string{
		"one word": "nothing", "a braille blank": "nothing\u2800in\u2800the\u2800catalog", "a Hangul filler": "nothing\u3164in\u3164the\u3164catalog", "nothing to see": "\u3164",
	} {
		t.Run(name, func(t *testing.T) {
			got := dependsOn(t, asset)
			assert.NotEqual(t, asset, got, "nothing tells the name from an answer of Marmot's own")
		})
	}
}

// An owner is a name too, which whoever makes a team chooses.
func TestTesterAnOwnersNameIsNotReadAsSeveral(t *testing.T) {
	p := &Proposal{Status: StatusPending, Path: PathDirect, TargetMRN: "a"}
	one := factOf(t, &Card{Owners: []string{"Payments, Security and Legal"}}, p, "Owner")
	assert.NotEqual(t, factOf(t, &Card{Owners: []string{"Payments", "Security", "Legal"}}, p, "Owner"), one)
}
