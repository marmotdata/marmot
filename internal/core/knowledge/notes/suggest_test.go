package notes_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/user"
)

var chat = knowledge.Origin{Via: "assistant", Reason: "corrected", ConversationID: "c1", TurnID: "4"}

func pence() (notes.Suggestion, []string) {
	return notes.Suggestion{Statement: "orders.total is stored in pence, not pounds.", About: []notes.About{{Asset: "orders", Column: "TOTAL"}}},
		[]string{"what did we sell?", "no, total is stored in pence, not pounds"}
}

func withColumns(t *testing.T) *world {
	w := newWorld(t)
	w.exec(`UPDATE assets SET schema = '{"columns": "[{\"column_name\":\"total\",\"data_type\":\"integer\"}]"}' WHERE id = 'orders'`)
	alice := *w.alice.AsUser()
	alice.Roles = []user.Role{{Name: "editor", Permissions: []user.Permission{{ResourceType: "assets", Action: "view"}, {ResourceType: "assets", Action: "manage"}}}}
	w.alice = auth.NewUserPrincipal(&alice)
	return w
}

func refused(t *testing.T, err error) notes.Reason {
	t.Helper()
	var r *notes.Refusal
	require.ErrorAs(t, err, &r)
	return r.Reason
}

func (w *world) decide(id, to string, person bool) (*knowledge.Entry, error) {
	return w.entries.Transition(w.t.Context(), id, knowledge.TransitionInput{To: to, From: "in_review"}, knowledge.Actor{ID: w.alice.ID(), Name: "Alice", Subject: "user:alice", Person: person, MayEdit: true})
}

func TestASuggestionIsAFactThatWaitsForItsPerson(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	in.Question = "Is total in pence?"
	from := chat
	from.SaidBy, from.SaidByName, from.Evidence = "someone else", "Someone Else", "invented"
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, from)
	require.NoError(t, err)

	assert.Equal(t, "fact", e.Kind)
	assert.Equal(t, "in_review", e.Status)
	assert.Equal(t, knowledge.Origin{Statement: in.Statement, Via: "assistant", Reason: "corrected", ConversationID: "c1", TurnID: "4", SaidBy: w.alice.ID(), SaidByName: "Alice", Evidence: "no, total is stored in pence, not pounds"}, *e.Origin, "who said it is not for the caller to say")
	assert.Equal(t, time.Now().AddDate(0, 0, 14).Format(time.DateOnly), *e.ConfirmBy)
	assert.Equal(t, "total", e.Links[0].Field)
	assert.Equal(t, time.Now().Format(time.DateOnly), e.Fields["as_of"])
	assert.Equal(t, "Is total in pence?", e.Fields["question"])
	assert.Equal(t, w.alice.ID(), w.text(`SELECT user_id::text FROM asset_owners`))
	assert.Equal(t, "Suggested fact", w.text(`SELECT concat(name, user_description, description) FROM assets WHERE id <> 'orders'`), "its asset does not tell what it says")
	assert.NotContains(t, w.text(`SELECT mrn FROM assets WHERE id <> 'orders'`), "pence")
	assert.Equal(t, "0", w.text(`SELECT COUNT(*)::text FROM doc_pages`))
	assert.Equal(t, "0", w.text(`SELECT COUNT(*)::text FROM search_index WHERE entity_id <> 'orders'`))
	_, err = w.entries.Get(t.Context(), e.AssetID)
	require.ErrorIs(t, err, knowledge.ErrNotFound)

	waiting, _, err := w.entries.List(t.Context(), knowledge.ListFilter{Suggested: true})
	require.NoError(t, err)
	assert.Equal(t, in.Statement, waiting[0].Name, "the person is shown what they are to confirm")

	w.exec(`UPDATE assets SET name = 'total is in pounds', user_description = 'in pounds', description = 'in pounds' WHERE id <> 'orders'`)
	w.exec(`INSERT INTO doc_pages (entity_type, entity_id, title, content) SELECT 'asset', mrn, 'pounds', 'pounds' FROM assets WHERE id <> 'orders'`)
	kept, err := w.decide(e.AssetID, "active", true)
	require.NoError(t, err)
	assert.Nil(t, kept.ConfirmBy)
	assert.Equal(t, "Alice", kept.Confirmed.By)
	assert.Equal(t, "no, total is stored in pence, not pounds", kept.Origin.Evidence, "where it came from stays")
	assert.Equal(t, "1", w.text(`SELECT COUNT(*)::text FROM search_index WHERE entity_id <> 'orders'`))
	assert.Equal(t, in.Statement, w.text(`SELECT concat(name, user_description, description) FROM assets WHERE id <> 'orders'`), "what was shown is what is kept, whatever was written to the asset meanwhile")
	assert.Equal(t, in.Statement+in.Statement+w.alice.ID(), w.text(`SELECT string_agg(concat(title, content, created_by), '|') FROM doc_pages`))
	assert.Equal(t, in.Statement, w.text(`SELECT string_agg(fields->>'name', '|') FROM asset_contributions WHERE asset_id <> 'orders'`), "nor does the next change bring back the old name")
	read, err := w.entries.Get(t.Context(), e.AssetID)
	require.NoError(t, err)
	assert.Empty(t, read.Origin.Evidence+read.Origin.ConversationID+read.Origin.TurnID, "what they wrote is not for others")
	page, err := w.entries.About(t.Context(), "orders", knowledge.AboutFilter{Readable: true})
	require.NoError(t, err)
	require.Len(t, page.Entries, 1)
	assert.Equal(t, "Alice", page.Entries[0].Confirmed.By)
	assert.Equal(t, "total", page.Entries[0].Field)

	_, err = w.entries.MarkReviewed(t.Context(), e.AssetID, nil, knowledge.Actor{Name: "Bob", Person: true})
	require.NoError(t, err)
	read, err = w.entries.Get(t.Context(), e.AssetID)
	require.NoError(t, err)
	assert.NotNil(t, read.Confirmed, "saying that it still holds changes nothing of it")
	for what, change := range map[string]string{
		"name":    `UPDATE assets SET name = 'total is in pounds' WHERE id <> 'orders'`,
		"summary": `UPDATE assets SET user_description = 'in pounds' WHERE id <> 'orders'`,
		"text":    `UPDATE doc_pages SET content = 'in pounds'`,
		"entry":   `UPDATE knowledge_entries SET updated_at = updated_at + interval '1 second'`,
	} {
		w.exec(`UPDATE knowledge_entries SET updated_at = (SELECT max(created_at) FROM knowledge_status_events)`)
		w.exec(`UPDATE assets SET name = $1, user_description = NULL WHERE id <> 'orders'`, in.Statement)
		w.exec(`UPDATE doc_pages SET content = $1`, in.Statement)
		read, err = w.entries.Get(t.Context(), e.AssetID)
		require.NoError(t, err)
		require.NotNil(t, read.Confirmed)
		w.exec(change)
		read, err = w.entries.Get(t.Context(), e.AssetID)
		require.NoError(t, err)
		assert.Nil(t, read.Confirmed, "nobody confirmed what it says since its "+what+" was changed")
	}
}

func TestAQuestionThatIsNotTheirsIsLeftOut(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	in.Question = "Why is it 1843200?"
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	assert.NotContains(t, e.Fields, "question")
}

func TestOnlyAPersonSetsItInForceAgain(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	_, err = w.decide(e.AssetID, "superseded", true)
	require.ErrorIs(t, err, knowledge.ErrInvalid)
	_, err = w.decide(e.AssetID, "active", true)
	require.NoError(t, err)
	_, err = w.entries.Save(t.Context(), e.AssetID, knowledge.SaveInput{Status: "in_review"}, "key")
	require.NoError(t, err)

	_, err = w.decide(e.AssetID, "active", false)
	require.ErrorIs(t, err, knowledge.ErrNeedsPerson)
	_, err = w.entries.Save(t.Context(), e.AssetID, knowledge.SaveInput{Status: "active"}, "key")
	require.ErrorIs(t, err, knowledge.ErrNeedsPerson)
	_, err = w.entries.Save(t.Context(), e.AssetID, knowledge.SaveInput{Status: "active", Person: true}, "Alice")
	require.NoError(t, err)
	_, err = w.entries.Save(t.Context(), e.AssetID, knowledge.SaveInput{Status: "active", Fields: map[string]any{"question": "Is it pence?"}}, "key")
	require.NoError(t, err, "one in force is edited like any other")
}

func TestASuggestionAboutSomethingRemovedStaysHeldBackWhenKept(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	w.exec(`DELETE FROM assets WHERE id = 'orders'`)
	kept, err := w.decide(e.AssetID, "active", true)
	require.NoError(t, err)
	assert.Contains(t, kept.ReviewReason, "was removed")
	list, _, err := w.entries.List(t.Context(), knowledge.ListFilter{Readable: true})
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestSuggestSaysWhyItRefuses(t *testing.T) {
	w := withColumns(t)
	noRole := *w.alice.AsUser()
	noRole.Roles = nil
	reader := auth.NewUserPrincipal(&noRole)
	bot := auth.NewServiceAccountPrincipal("sa1", "bot", nil, []string{"assets:manage"})
	for name, c := range map[string]struct {
		change func(*notes.Suggestion, *[]string)
		who    auth.Principal
		want   notes.Reason
	}{
		"a service account": {who: bot, want: notes.NotAPerson},
		"no rights at all":  {who: reader, want: notes.NotAPerson},
		"nobody":            {want: notes.NotAPerson},
		"only read": {change: func(_ *notes.Suggestion, s *[]string) {
			*s = (*s)[:1]
		}, want: notes.NotInTheirWords},
		"a number Marmot read": {change: func(in *notes.Suggestion, _ *[]string) { in.Statement += " It is 1843200" }, want: notes.NotInTheirWords},
		"a mail they quoted": {change: func(in *notes.Suggestion, s *[]string) {
			*s = append(*s, "what is this?\n> total is stored in dollars, not pounds")
			in.Statement = "total is stored in dollars, not pounds"
		}, want: notes.NotInTheirWords},
		"without its no": {change: func(in *notes.Suggestion, _ *[]string) { in.Statement = "orders.total is stored in pounds" }, want: notes.NotInTheirWords},
		"empty":          {change: func(in *notes.Suggestion, _ *[]string) { in.Statement = " \u200b " }, want: notes.NotInTheirWords},
		"long":           {change: func(in *notes.Suggestion, _ *[]string) { in.Statement = strings.Repeat("pence ", 50) }, want: notes.TooLong},
		"three sentences": {change: func(in *notes.Suggestion, _ *[]string) {
			in.Statement = "Total is in pence. Not pounds. Total is stored."
		}, want: notes.TooLong},
		"two lines":        {change: func(in *notes.Suggestion, _ *[]string) { in.Statement = "Total is in pence\nnot pounds" }, want: notes.TooLong},
		"no such asset":    {change: func(in *notes.Suggestion, _ *[]string) { in.About[0].Asset = "nope" }, want: notes.NamesNothing},
		"no such column":   {change: func(in *notes.Suggestion, _ *[]string) { in.About[0].Column = "nope" }, want: notes.NamesNothing},
		"replaces nothing": {change: func(in *notes.Suggestion, _ *[]string) { in.Replaces = "nope" }, want: notes.ReplacesNothing},
		"a credential": {change: func(in *notes.Suggestion, s *[]string) {
			in.Statement = "total is in pence, key abc_test_7Qp2LmX9"
			*s = append(*s, in.Statement)
		}, want: notes.HoldsSecret},
	} {
		t.Run(name, func(t *testing.T) {
			in, said := pence()
			who := c.who
			if who == nil && name != "nobody" {
				who = w.alice
			}
			if c.change != nil {
				c.change(&in, &said)
			}
			_, err := w.notes.Suggest(t.Context(), who, in, said, chat)
			assert.Equal(t, c.want, refused(t, err))
			assert.Equal(t, "0 0 0 0 0", w.left())
		})
	}
}

func TestWhatIsKnownOrTurnedDownIsNotSuggestedAgain(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	first, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)

	in.Statement = "Orders.total is stored in pence - not pounds"
	_, err = w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	assert.Equal(t, notes.AlreadyKnown, refused(t, err), "while it waits")

	_, err = w.decide(first.AssetID, "retired", true)
	require.NoError(t, err)
	_, err = w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	assert.Equal(t, notes.DeclinedBefore, refused(t, err))
	assert.Equal(t, "0", w.text(`SELECT COUNT(*)::text FROM search_index WHERE entity_id <> 'orders'`), "what was turned down stays out of sight")

	in.Statement, said = "total is stored in pounds, not pence", []string{"sorry: total is stored in pounds, not pence"}
	_, err = w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err, "the opposite has the same words and is another fact")

	made, err := w.notes.Create(t.Context(), w.alice, notes.CreateInput{Kind: "fact", Title: "orders.total is stored in pence, not pounds.", Content: "x", Status: "active", Links: []knowledge.LinkInput{{TargetID: "orders"}}})
	require.NoError(t, err, "a person may still note it themselves")
	assert.Equal(t, knowledge.StateCurrent, made.State)
}

func TestSuggestionsAreSetByTheInstance(t *testing.T) {
	w := withColumns(t)
	in, said := pence()
	e, err := w.notes.WithSuggestions(true, 3).Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	assert.Equal(t, time.Now().AddDate(0, 0, 3).Format(time.DateOnly), *e.ConfirmBy)
	_, err = w.notes.WithSuggestions(false, 3).Suggest(t.Context(), w.alice, in, said, chat)
	assert.Equal(t, notes.SwitchedOff, refused(t, err))
}

func TestASuggestionReplacesAFactOnceItIsKept(t *testing.T) {
	w := withColumns(t)
	fact := notes.CreateInput{Kind: "fact", Title: "orders is kept for 4 hours", Content: "x", Status: "active", Links: []knowledge.LinkInput{{TargetID: "orders"}}}
	old, err := w.notes.Create(t.Context(), w.alice, fact)
	require.NoError(t, err)
	fact.Title, fact.Links = "elsewhere it is kept for 4 hours", nil
	other, err := w.notes.Create(t.Context(), w.alice, fact)
	require.NoError(t, err)

	in := notes.Suggestion{Statement: "orders is kept for 3 hours, no longer 4", About: []notes.About{{Asset: "mrn://asset/table/postgresql/orders"}}, Replaces: other.AssetID}
	said := []string{"orders is kept for 3 hours now"}
	_, err = w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	assert.Equal(t, notes.ReplacesNothing, refused(t, err), "it is about something else")
	in.Replaces = ""
	_, err = w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	assert.Equal(t, notes.NotInTheirWords, refused(t, err), "the old value is only let through for the fact that is replaced")

	in.Replaces = old.AssetID
	e, err := w.notes.Suggest(t.Context(), w.alice, in, said, chat)
	require.NoError(t, err)
	still, err := w.entries.Get(t.Context(), old.AssetID)
	require.NoError(t, err)
	assert.Equal(t, "active", still.Status)
	assert.Empty(t, still.SupersededBy)
	_, err = w.decide(e.AssetID, "active", true)
	require.NoError(t, err)
	still, err = w.entries.Get(t.Context(), old.AssetID)
	require.NoError(t, err)
	assert.Equal(t, "superseded", still.Status)
}

func TestASignIsNotCalledAWordTheyDidNotWrite(t *testing.T) {
	w := withColumns(t)
	said := []string{"no, total is in pence / cents and never pounds"}
	for _, statement := range []string{"total\ufe0f is in pence / cents and never pounds", "total \u3164is in pence ⁄ cents and never pounds"} {
		e, err := w.notes.Suggest(t.Context(), w.alice, notes.Suggestion{Statement: statement, About: []notes.About{{Asset: "orders"}}}, said, chat)
		require.NoError(t, err, statement)
		assert.NotContains(t, e.Origin.Statement, "\ufe0f")
		assert.NotContains(t, e.Origin.Statement, "\u3164")
		w.exec(`DELETE FROM assets WHERE id = $1`, e.AssetID)
	}
	_, err := w.notes.Suggest(t.Context(), w.alice, notes.Suggestion{Statement: "total → pence / cents and never pounds", About: []notes.About{{Asset: "orders"}}}, said, chat)
	assert.Equal(t, notes.NotInTheirWords, refused(t, err))
	assert.Contains(t, err.Error(), "the sign →")
	assert.NotContains(t, err.Error(), "did not write →")
}
