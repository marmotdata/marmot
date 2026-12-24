package datapage

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// changingClass is a catalogue whose word on a table changes.
type changingClass struct{ held sensitivity.Held }

func (c *changingClass) Classify(context.Context, sensitivity.Origin) sensitivity.Held { return c.held }

// addressClass finds only email addresses.
type addressClass struct{}

func (addressClass) Classify(_ context.Context, o sensitivity.Origin) sensitivity.Held {
	if o.Address {
		return sensitivity.Held{Class: sensitivity.UntracedText, Why: "Read text that holds an email address"}
	}
	return sensitivity.Held{Class: sensitivity.Clean}
}

func (w *world) linked(t *testing.T) (*Page, string) {
	t.Helper()
	p := w.make(t)
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	token, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.NoError(t, err)
	return p, token
}

func (w *world) openLink(t *testing.T, token string) error {
	t.Helper()
	ran := w.q.count()
	err := w.OpenLink(t.Context(), token, func(*OutsideView) {})
	assert.Equal(t, ran, w.q.count(), "looking never runs a query")
	return err
}

func TestALinkOpensItsPage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	_, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.ErrorIs(t, err, ErrLinksOff, "links are off until an administrator allows them")
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	for _, days := range []int{0, 1, 90, -7} {
		_, err = w.MakeLink(t.Context(), w.ana, p.ID, days)
		require.ErrorIs(t, err, ErrLinkDays)
	}
	_, err = w.MakeLink(t.Context(), w.ben, p.ID, 7)
	require.ErrorIs(t, err, ErrNotFound)
	w.share(t, p, ShareWith{Person: w.ben}, true)
	_, err = w.MakeLink(t.Context(), w.ben, p.ID, 7)
	require.ErrorIs(t, err, ErrNotFound, "whoever a page is shared with gives it to nobody")

	token, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.NoError(t, err)
	assert.Len(t, token, 43)
	var v *OutsideView
	require.NoError(t, w.OpenLink(t.Context(), token, func(o *OutsideView) { v = o }))
	assert.Equal(t, "ana", v.Owner)
	assert.Equal(t, p.Title, v.Title)
	s, err := w.Sharing(t.Context(), w.ana, p.ID)
	require.NoError(t, err)
	assert.Equal(t, &SharingLink{Allowed: true, Current: &Link{EndsAt: w.at.AddDate(0, 0, 7), Days: 7, Openings: 1}}, s.Link)

	var stored string
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT row_to_json(l)::text FROM page_links l`).Scan(&stored))
	assert.NotContains(t, stored, token)
	assert.Contains(t, stored, hex.EncodeToString(hashOf(token)))
}

func TestWhatEndsALink(t *testing.T) {
	t.Parallel()
	sensitive := sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read depots, which is tagged PII"}
	for name, c := range map[string]struct {
		end func(*testing.T, *world, *Page)
		// back undoes it, after which the link opens again when again is set
		back  func(*testing.T, *world, *Page)
		again bool
	}{
		"its time": {end: func(_ *testing.T, w *world, _ *Page) { w.at = w.at.AddDate(0, 0, 7) }},
		"its owner": {end: func(t *testing.T, w *world, p *Page) {
			require.NoError(t, w.EndLink(t.Context(), w.ana.ID(), p.ID))
		}},
		"a new link": {end: func(t *testing.T, w *world, p *Page) {
			_, err := w.MakeLink(t.Context(), w.ana, p.ID, 30)
			require.NoError(t, err)
		}},
		"an administrator": {end: func(t *testing.T, w *world, p *Page) { require.NoError(t, w.Close(t.Context(), p.ID, w.ben.ID())) }},
		"links are switched off": {
			end: func(t *testing.T, w *world, _ *Page) {
				require.NoError(t, w.AllowLinks(t.Context(), false, w.ana.ID()))
			},
			back: func(t *testing.T, w *world, _ *Page) { require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID())) },
		},
		"the page is deleted": {end: func(t *testing.T, w *world, p *Page) { require.NoError(t, w.Delete(t.Context(), w.ana.ID(), p.ID)) }},
		"the owner is gone": {end: func(t *testing.T, w *world, _ *Page) {
			_, err := w.db.Exec(t.Context(), `DELETE FROM users WHERE username = 'ana'`)
			require.NoError(t, err)
		}},
		"the owner is switched off": {
			end: func(t *testing.T, w *world, _ *Page) {
				_, err := w.db.Exec(t.Context(), `UPDATE users SET active = false WHERE username = 'ana'`)
				require.NoError(t, err)
			},
			back: func(t *testing.T, w *world, _ *Page) {
				_, err := w.db.Exec(t.Context(), `UPDATE users SET active = true WHERE username = 'ana'`)
				require.NoError(t, err)
			},
		},
		"the owner may not query": {
			end:  func(_ *testing.T, w *world, _ *Page) { w.refuse(w.ana) },
			back: func(_ *testing.T, w *world, _ *Page) { w.refuse() }, again: true,
		},
		"the catalogue says it is sensitive": {
			end: func(_ *testing.T, w *world, _ *Page) { w.deps.Classifier = &changingClass{held: sensitive} },
			back: func(_ *testing.T, w *world, _ *Page) {
				w.deps.Classifier = fixedClass(sensitivity.Clean)
			}, again: true,
		},
		"a column is renamed in the catalogue": {
			end:  func(_ *testing.T, w *world, _ *Page) { w.cat.listed = []string{"parcels.depot"} },
			back: func(_ *testing.T, w *world, _ *Page) { w.cat.listed = usual }, again: true,
		},
		"a table is tagged internal": {
			end:  func(_ *testing.T, w *world, _ *Page) { w.cat.labels = []Label{{On: "parcels", Name: "internal"}} },
			back: func(_ *testing.T, w *world, _ *Page) { w.cat.labels = nil }, again: true,
		},
		"the catalogue cannot be read": {
			end:  func(_ *testing.T, w *world, _ *Page) { w.cat.err = errors.New("down") },
			back: func(_ *testing.T, w *world, _ *Page) { w.cat.err = nil }, again: true,
		},
		"the source is closed to queries": {
			end:  func(_ *testing.T, w *world, _ *Page) { w.q.gone = true },
			back: func(_ *testing.T, w *world, _ *Page) { w.q.gone = false }, again: true,
		},
		"an email address is read": {end: func(t *testing.T, w *world, p *Page) {
			w.deps.Classifier = addressClass{}
			w.q.rows[byDepot] = [][]any{{"ana@example.com", int64(40)}, {"Hull", int64(2)}}
			require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, 1))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			p, token := w.linked(t)
			require.NoError(t, w.openLink(t, token))
			c.end(t, w, p)
			require.ErrorIs(t, w.openLink(t, token), ErrNoLink)
			if c.back != nil {
				c.back(t, w, p)
				if err := w.openLink(t, token); c.again {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, ErrNoLink)
				}
			}
		})
	}
}

func TestAPageThatMayShowSensitiveDataGetsNoLink(t *testing.T) {
	t.Parallel()
	for _, class := range []sensitivity.Class{sensitivity.Sensitive, sensitivity.UntracedText, sensitivity.Unknown, "", "Clean"} {
		w := newWorld(t)
		p := w.make(t)
		require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
		w.deps.Classifier = &changingClass{held: sensitivity.Held{Class: class, Why: "why"}}
		_, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
		var refused *Refusal
		require.ErrorAs(t, err, &refused, class)
		assert.Equal(t, &Refusal{For: "data", Why: "why"}, refused)
		s, err := w.Sharing(t.Context(), w.ana, p.ID)
		require.NoError(t, err)
		assert.Equal(t, refused, s.Link.Refused)
		assert.Nil(t, s.Link.Current)
	}
	// Words of a model that had read something else
	w := newWorld(t)
	d := w.draft()
	d.Holds = sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read payroll"}
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	_, err = w.MakeLink(t.Context(), w.ana, id, 7)
	require.Equal(t, &Refusal{For: "text", Why: "Read payroll"}, err)

	// Figures read while their table was marked are checked again when they are read again
	w = newWorld(t)
	w.deps.Classifier = &changingClass{held: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read parcels, tagged pii"}}
	p := w.make(t)
	w.deps.Classifier = fixedClass(sensitivity.Clean)
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.Equal(t, &Refusal{For: "read", Why: "Read parcels, tagged pii"}, err)
	require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, 1))
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.NoError(t, err)

	w.q.gone = true
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.Equal(t, &Refusal{For: "source"}, err)
}

func TestDataMarkedInternalGetsNoLinkAndIsSharedInside(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	_, err := w.db.Exec(t.Context(), `INSERT INTO glossary_terms (name, definition, tags, deleted_at) VALUES
		('Unit cost', 'x', '{finance,"Internal use only"}', NULL), ('Late', 'x', '{ops}', NULL), ('Gone', 'x', '{internal}', now())`)
	require.NoError(t, err)
	for _, c := range []struct {
		label Label
		why   string
	}{
		{Label{On: "parcels", Name: "Internal"}, "Read parcels, tagged Internal"},
		{Label{On: "parcels.late", Name: "internal-only", Term: true}, "Read parcels.late, marked internal-only"},
		{Label{On: "parcels.late", Name: "Unit cost", Term: true}, "Read parcels.late, marked Unit cost, which is tagged Internal use only"},
		{Label{On: "parcels", Name: "Late", Term: true}, ""},
		{Label{On: "parcels", Name: "Gone", Term: true}, ""},
		{Label{On: "parcels", Name: "Unit cost"}, ""},
	} {
		w.cat.labels = []Label{{On: "parcels", Name: "logistics"}, c.label}
		_, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
		s, serr := w.Sharing(t.Context(), w.ana, p.ID)
		require.NoError(t, serr)
		assert.Empty(t, s.Found, "it is not sensitive to colleagues")
		if c.why == "" {
			require.NoError(t, err, c.label)
			assert.Nil(t, s.Link.Refused)
			continue
		}
		assert.Equal(t, &Refusal{For: "internal", Why: c.why}, err)
		assert.Equal(t, &Refusal{For: "internal", Why: c.why}, s.Link.Refused)
	}
	w.cat.labels = []Label{{On: "parcels", Name: "internal"}}
	w.share(t, p, ShareWith{Person: w.ben}, false)
	_, err = w.opens(t, w.ben, p.ID)
	require.NoError(t, err)
}

func TestIsInternal(t *testing.T) {
	t.Parallel()
	for label, want := range map[string]bool{
		"internal": true, "INTERNAL": true, "internal_only": true, "InternalOnly": true, "Internal use only": true, "classification:internal": true, "Internal (C2)": true, "company-internal": true, "internal: true": true,
		"": false, "not internal": false, "non-internal": false, "Internal audit": false, "Internal rate of return": false, "internal=false": false, "No longer internal": false, "Internal staff only": true, "international": false, "external": false,
	} {
		assert.Equal(t, want, isInternal(label), label)
	}
}

func TestWrongLinksTakeNothingFromARightOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	_, token := w.linked(t)
	wrong := "A" + token[1:]
	if wrong == token {
		wrong = "B" + token[1:]
	}
	for range 200 {
		require.ErrorIs(t, w.openLink(t, wrong), ErrNoLink)
	}
	for _, bad := range []string{"", token[:42], token + "A", token + "=", " " + token[1:]} {
		require.ErrorIs(t, w.openLink(t, bad), ErrNoLink)
	}
	for range 60 {
		require.NoError(t, w.openLink(t, token))
	}
	require.ErrorIs(t, w.openLink(t, token), ErrLinkBusy)
	w.at = w.at.Add(time.Second)
	require.NoError(t, w.openLink(t, token))
}

func TestNoLinkOutlivesTheSwitch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	for range 20 {
		require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
		var group sync.WaitGroup
		group.Go(func() { _, _ = w.MakeLink(context.Background(), w.ana, p.ID, 7) })
		group.Go(func() { assert.NoError(t, w.AllowLinks(context.Background(), false, w.ana.ID())) })
		group.Wait()
		var left int
		require.NoError(t, w.db.QueryRow(t.Context(), `SELECT count(*) FROM page_links`).Scan(&left))
		require.Zero(t, left)
	}
}

func TestAnAdministratorSeesWhatIsShared(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p, _ := w.linked(t)
	d := w.draft()
	d.MadeFrom, d.Title = 8, "Nobody else's business"
	_, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	w.share(t, p, ShareWith{Person: w.ben}, false)
	w.share(t, p, ShareWith{TeamID: w.team(t, "movers", w.ben)}, false)
	open, err := w.OpenPages(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []OpenPage{{ID: p.ID, Title: p.Title, Owner: "ana", People: 1, Teams: 1, Link: &Link{EndsAt: w.at.AddDate(0, 0, 7), Days: 7}}}, open)
	require.NoError(t, w.Close(t.Context(), p.ID, w.ben.ID()))
	open, err = w.OpenPages(t.Context())
	require.NoError(t, err)
	assert.Empty(t, open)
	_, err = w.opens(t, w.ben, p.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, w.Close(t.Context(), "sharing", w.ben.ID()), ErrNotFound)
}

func TestANewLinkLastsItsWholeTimeAndCountsItsOwnOpenings(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p, old := w.linked(t)
	require.NoError(t, w.openLink(t, old))
	w.at = w.at.AddDate(0, 0, 5)
	token, err := w.MakeLink(t.Context(), w.ana, p.ID, 30)
	require.NoError(t, err)
	s, err := w.Sharing(t.Context(), w.ana, p.ID)
	require.NoError(t, err)
	assert.Equal(t, &Link{EndsAt: w.at.AddDate(0, 0, 30), Days: 30}, s.Link.Current)
	require.ErrorIs(t, w.openLink(t, old), ErrNoLink)
	require.NoError(t, w.openLink(t, token))
}

// A figure of the time when its table was internal stays inside, also once the table no longer is.
func TestWhatAnInternalFigureWasStaysInside(t *testing.T) {
	t.Parallel()
	for _, internal := range []bool{false, true} {
		w := newWorld(t)
		p, _ := w.linked(t)
		w.q.set(overall, []any{int64(43)})
		if internal {
			w.cat.labels = []Label{{On: "parcels", Name: "internal"}}
		}
		require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, p.Version))
		w.cat.labels = nil
		p = w.get(t, p.ID)
		i := slices.IndexFunc(p.Results, func(r Result) bool { return r.Was != nil })
		require.GreaterOrEqual(t, i, 0, "its owner sees what it was")
		token, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
		require.NoError(t, err)
		require.NoError(t, w.OpenLink(t.Context(), token, func(v *OutsideView) { assert.Equal(t, internal, v.Results[i].Was == nil) }))
	}
}
