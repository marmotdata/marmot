package sensitivity

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

func TestACardIsJudgedByWhatMarmotTellsByNow(t *testing.T) {
	const at = "mrn://asset/table/postgresql/shop.public.crates"
	crates := Asset{MRN: at, Name: "crates", Columns: []Column{{Name: "status"}, {Name: "email"}}}
	was := Card(t.Context(), fakeCatalog{assets: map[string]Asset{at: crates}}, at)
	require.Len(t, was, 1)
	assert.Equal(t, []string{"email"}, was[0].Columns)

	now := func(c fakeCatalog, o Origin) Class {
		return NewClassifier(c).Classify(t.Context(), Origin{Kind: Catalog, Beside: []Origin{o}}).Class
	}
	assert.Equal(t, Clean, now(fakeCatalog{assets: map[string]Asset{at: crates}}, was[0]))
	tagged := crates
	tagged.Tags = []string{"pii"}
	assert.Equal(t, Sensitive, now(fakeCatalog{assets: map[string]Asset{at: tagged}}, was[0]))
	assert.Equal(t, UntracedText, now(fakeCatalog{}, was[0]), "a table that is gone")
	assert.Empty(t, Card(t.Context(), fakeCatalog{assets: map[string]Asset{at: tagged}}, at), "it has no more to leave out")

	// Where it can't be read at first, the card is taken to have told everything
	unread := Card(t.Context(), fakeCatalog{unreadable: map[string]bool{at: true}}, at)
	require.Len(t, unread, 1)
	assert.Equal(t, Sensitive, now(fakeCatalog{assets: map[string]Asset{at: crates}}, unread[0]))
	assert.Equal(t, Clean, NewClassifier(nil).Classify(t.Context(), was[0]).Class, "what is asked without a catalogue is what a fresh card is")
}

func TestACardLeavesOutTheColumnsThatAreHeld(t *testing.T) {
	columns := []Column{{Name: "id"}, {Name: "Contact"}, {Name: "contact.email"}, {Name: "contact.town"}, {Name: "lines[]"}, {Name: "lines[].note"}, {Name: "lines[].note.by"}, {Name: "linesman"}, {Name: "a.b"}, {Name: "a"}, {Name: "a.b.c"}, {Name: "a.d"}}
	pii := []string{"pii"}
	for _, a := range []Asset{
		{Name: "crates"},
		{Name: "crates", Columns: columns},
		{Name: "crates", Columns: columns, Marked: []Column{{Name: "LINES.note", Labels: pii}, {Name: "gone", Labels: pii}}},
		{Name: "crates", Columns: columns, Marked: []Column{{Name: "a.b", Labels: pii}}},
		{Name: "crates", Columns: columns, Marked: []Column{{Name: "a.gone.c", Description: "Confidential"}}},
		{Name: "crates", Columns: columns, Tags: pii},
		{Name: "crates", Columns: columns, Description: "Confidential"},
	} {
		var want []string
		for _, c := range a.Columns {
			if a.ColumnHeld(c.Name) {
				want = append(want, c.Name)
			}
		}
		assert.Equal(t, want, a.leftOut())
	}
}

// Every message of a conversation has all its cards judged.
func BenchmarkTenCardsJudged(b *testing.B) {
	const at = "mrn://asset/table/postgresql/shop.public.wide"
	for _, n := range []int{1000, 8000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			wide := Asset{MRN: at, Name: "wide"}
			for i := range n {
				wide.Columns = append(wide.Columns, Column{Name: fmt.Sprintf("measure_%d", i)})
			}
			catalogue := fakeCatalog{assets: map[string]Asset{at: wide}}
			all := Origin{Kind: Marmot}
			for range 10 {
				all.Beside = append(all.Beside, Card(b.Context(), catalogue, at)...)
			}
			for b.Loop() {
				if NewClassifier(catalogue).Classify(b.Context(), all).Class != Clean {
					b.Fatal("not clean")
				}
			}
		})
	}
}

// Taking back that a table isn't about people counts, also where the columns alone would not say so.
func TestACardKnowsThatATableWasSaidNotToBeAboutPeople(t *testing.T) {
	const at = "mrn://asset/table/postgresql/shop.public.hospital_beds"
	beds := Asset{MRN: at, Name: "hospital_beds", Columns: []Column{{Name: "status"}, {Name: "unit"}}}
	said := beds
	require.True(t, said.Heed(assetdetail.NotPeople{Name: beds.Name}))
	card := Card(t.Context(), fakeCatalog{assets: map[string]Asset{at: said}}, at)
	require.Len(t, card, 1)
	now := func(a Asset) Class {
		return NewClassifier(fakeCatalog{assets: map[string]Asset{at: a}}).Classify(t.Context(), card[0]).Class
	}
	assert.Equal(t, Clean, now(said))
	assert.Equal(t, Sensitive, now(beds))
}
