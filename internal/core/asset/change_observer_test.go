package asset

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

type heard []string

func (h *heard) AssetCreated(_ context.Context, a *Asset) { *h = append(*h, "created "+*a.Name) }
func (h *heard) AssetDeleted(_ context.Context, a *Asset) { *h = append(*h, "deleted "+*a.Name) }
func (h *heard) AssetUpdated(_ context.Context, a *Asset, changed []string) {
	*h = append(*h, "updated "+*a.Name+": "+strings.Join(changed, " "))
}

func TestWhatAnUpdateIsHeardAs(t *testing.T) {
	name := "orders"
	stub, known := &Asset{Name: &name, IsStub: true}, &Asset{Name: &name}
	quiet, contributed := UpdateInput{SkipNotification: true}, UpdateInput{SkipNotification: true, contributed: true}
	for what, tc := range map[string]struct {
		was, now *Asset
		input    UpdateInput
		changed  []string
		want     heard
	}{
		"an edit":                              {known, known, UpdateInput{}, []string{FieldTags, FieldMetadata}, heard{"updated orders: tags metadata"}},
		"an edit of metadata alone":            {known, known, UpdateInput{}, []string{FieldMetadata}, heard{"updated orders: metadata"}},
		"an edit that changes nothing":         {known, known, UpdateInput{}, nil, nil},
		"a source with a new tag and values":   {known, known, contributed, []string{FieldTags, FieldMetadata}, heard{"updated orders: tags"}},
		"a source with new values only":        {known, known, contributed, []string{FieldMetadata}, nil},
		"a quiet part of another write":        {known, known, quiet, []string{FieldTags}, nil},
		"a mention that something describes":   {stub, known, contributed, []string{FieldMetadata}, heard{"created orders"}},
		"an asset that is only mentioned now":  {known, stub, contributed, nil, heard{"deleted orders"}},
		"a mention that stays one":             {stub, stub, contributed, []string{FieldTags}, nil},
		"a mention somebody described by hand": {stub, known, UpdateInput{}, []string{FieldTags}, heard{"created orders"}},
	} {
		var other, got heard
		(&service{changeObservers: changeObservers{&other, &got}}).observeUpdate(t.Context(), tc.was, tc.now, &tc.input, tc.changed)
		assert.Equal(t, tc.want, got, what)
		assert.Equal(t, tc.want, other, "%s: every observer hears of it", what)
		(&service{}).observeUpdate(t.Context(), tc.was, tc.now, &tc.input, tc.changed)
	}
}

func TestTheOrderOfTagsIsNoChange(t *testing.T) {
	was := &Asset{Tags: []string{"pii", "gold"}}
	assert.Empty(t, detectChangedFields(was, &UpdateInput{Tags: []string{"gold", "pii"}}))
	assert.Equal(t, []string{FieldTags}, detectChangedFields(was, &UpdateInput{Tags: []string{"gold"}}))
	assert.Equal(t, []string{"pii", "gold"}, was.Tags, "the asset keeps its order")
}

type deaf struct{}

func (deaf) AssetCreated(context.Context, *Asset)           { panic("the row of Ada") }
func (deaf) AssetDeleted(context.Context, *Asset)           { panic("the row of Ada") }
func (deaf) AssetUpdated(context.Context, *Asset, []string) { panic("the row of Ada") }

func TestAnObserverThatPanicsKeepsNoOtherFromHearing(t *testing.T) {
	name := "orders"
	var got heard
	all := changeObservers{deaf{}, &got}
	a := &Asset{ID: "a1", Name: &name}
	all.AssetCreated(t.Context(), a)
	all.AssetUpdated(t.Context(), a, []string{FieldTags})
	all.AssetDeleted(t.Context(), a)
	assert.Equal(t, heard{"created orders", "updated orders: tags", "deleted orders"}, got)
}
