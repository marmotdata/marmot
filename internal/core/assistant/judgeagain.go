package assistant

import (
	"context"
	"slices"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// readFrom is where a result in a conversation's history came from, kept so that it can be judged again by what the catalogue says of it later. Call is the ID of the call it answered, and empty for one the model was given as text.
type readFrom struct {
	Call string `json:"call,omitempty"`
	From label  `json:"from"`
	// Draws is set for a note of Marmot's that may repeat something of any result before it.
	Draws bool `json:"draws,omitempty"`
}

// hasCard reports whether a text has a card in it, which Marmot may tell less of later.
func hasCard(o sensitivity.Origin) bool { return o.IsCard() || slices.ContainsFunc(o.Beside, hasCard) }

func judgedAgain(o sensitivity.Origin) bool { return needsLookup(o) || hasCard(o) }

// readIn is what a turn holds that the catalogue has a say in. Anything else is judged once and for all when it is sent.
func readIn(t modelconn.Turn) []readFrom {
	var out []readFrom
	for _, r := range t.Results {
		if judgedAgain(r.From) {
			out = append(out, readFrom{Call: r.CallID, From: label(r.From)})
		}
	}
	for _, p := range t.Text {
		if judgedAgain(p.From) {
			out = append(out, readFrom{From: label(p.From)})
		}
	}
	return out
}

// owed is what a model still has to hear of its calls, without those results that neither it nor the model the rule goes on with may be given. One of them would have the whole message refused, with the results that may go. What came of the changes just decided on is new to the model, so of that the person is told as of any result a model is refused. One that may go once a part of it is left out stays whole, since lighter does that.
func (s *Service) owed(ctx context.Context, chat modelconn.Session, results []modelconn.Result, decided []string) []modelconn.Result {
	out := slices.Clone(results)
	for i, r := range out {
		if !judgedAgain(r.From) || slices.Contains(decided, r.CallID) {
			continue
		}
		_, rest, _ := without(r.Content, r.From)
		if h := chat.Classify(ctx, rest); h.Class != sensitivity.Clean && !s.models.MayGoOn(ctx, chat.Connection().ID, h) {
			out[i].Content, out[i].From = notSent, byMarmot
		}
	}
	return out
}

// told is where the looks at columns came from that the model may be told of.
func (t *turnRows) told() sensitivity.Origin {
	return withLooks(byMarmot, slices.DeleteFunc(slices.Clone(t.listed), func(o sensitivity.Origin) bool { return !t.mayHave(o, true) })...)
}

// judgeAgain leaves out of chat's history the results that its connection may no longer be given, as when a table was tagged after it was read. It returns what stays and what that holds, and false when the model was given one of them as text, which can't be left out by itself.
func (s *Service) judgeAgain(ctx context.Context, chat modelconn.Session, read []readFrom) ([]readFrom, sensitivity.Held, bool) {
	holds := sensitivity.Held{Class: sensitivity.Clean}
	if len(read) == 0 {
		return read, holds, true
	}
	may := func(h sensitivity.Held) bool {
		return h.Class == sensitivity.Clean || s.models.MayHave(ctx, chat.Connection().ID, h)
	}
	together := sensitivity.Origin{Kind: sensitivity.Marmot}
	for _, r := range read {
		together.Beside = append(together.Beside, sensitivity.Origin(r.From))
	}
	if all := chat.Classify(ctx, together); may(all) {
		return read, all, true
	}
	// Some servers give the calls of every reply the same IDs, so one that goes takes any other of its ID with it
	gone := map[string]bool{}
	for _, r := range read {
		h := chat.Classify(ctx, sensitivity.Origin(r.From))
		switch {
		case !may(h):
			gone[r.Call] = true
		case !r.Draws || len(gone) == 0:
			holds = holds.With(h)
			continue
		}
		if r.Call == "" {
			return nil, holds, false
		}
	}
	chat.TrimResults(func(r llm.PastResult) (string, bool) { return notSent, gone[r.CallID] })
	return slices.DeleteFunc(slices.Clone(read), func(r readFrom) bool { return gone[r.Call] }), holds, true
}
