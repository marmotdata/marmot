package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
)

// Answerer answers a question about one asset from the catalog, counting only what the viewer may see.
type Answerer interface {
	Ask(ctx context.Context, viewer auth.Principal, q answers.Question, about string, shown int) (*answers.Answer, error)
}

// WithAnswers offers the answer tool.
func (s *Server) WithAnswers(a Answerer) *Server {
	s.answers = a
	return s
}

const answerDescription = `Marmot's own count for one asset: what stops if it does (stops), what it is part of, needs and is needed by (what), where to change it (where_changed), what installs after it (waits), what went wrong upstream of it (why). Use it for how many, what breaks and what caused it, and repeat its numbers and what it says isn't known. It can't say what changed lately.`

type AnswerInput struct {
	Question string `json:"question" jsonschema:"stops, what, where_changed, waits or why"`
	About    string `json:"about" jsonschema:"Asset ID, MRN or exact name"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Names per list, default 20, at most 500"`
}

// AnswerOutput has the numbers beside the words, which are all a client needs that shows only the structured part.
type AnswerOutput struct {
	Counts map[string]answers.Count `json:"counts"`
	// IDs are of the assets named, the cause first in an answer to why.
	IDs []string `json:"ids"`
	// Entries are those of them that are knowledge entries, for whoever judges by itself what an entry may be shown to.
	Entries []string `json:"entries,omitempty"`
	Text    string   `json:"text"`
}

func (tc *ToolContext) answer(ctx context.Context, _ *mcpsdk.CallToolRequest, in AnswerInput) (*mcpsdk.CallToolResult, AnswerOutput, error) {
	about := strings.TrimSpace(in.About)
	if about == "" {
		return toolError(codeInvalidArgument, "Give about: the asset's ID, MRN or exact name."), AnswerOutput{}, nil
	}
	question := answers.Question(strings.ToLower(strings.TrimSpace(in.Question)))
	if question == "changed" || question == "what_changed" {
		return toolError(codeInvalidArgument, "answer can't say yet what changed lately, so say that isn't known. where_changed says where the asset is changed, such as the repository it is installed from."), AnswerOutput{}, nil
	}
	limit, _ := pageBounds(in.Limit, 0, answers.DefaultShown, answers.MaxShown)
	a, err := tc.answers.Ask(ctx, tc.principal, question, about, limit)
	var missing *answers.NotFound
	switch {
	case errors.Is(err, answers.ErrQuestion):
		return toolError(codeInvalidArgument, "question must be stops, what, where_changed, waits or why."), AnswerOutput{}, nil
	case errors.As(err, &missing):
		return toolError(codeNotFound, notHere(missing.Near)), AnswerOutput{}, nil
	case errors.Is(err, answers.ErrBusy):
		return toolError(codeUnavailable, "Marmot is working out too many answers just now. Try once more in a few seconds."), AnswerOutput{}, nil
	case err != nil:
		log.Warn().Err(err).Msg("MCP answer failed")
		return unavailable("work that out"), AnswerOutput{}, nil
	}
	tc.recordLookup(ctx, lookups.CategoryLineage)
	text := answerText(a)
	return textResult(text), AnswerOutput{Counts: a.Says.Counts, IDs: a.IDs, Entries: entriesIn(a), Text: text}, nil
}

// entriesIn are the ids of the knowledge entries an answer names.
func entriesIn(a *answers.Answer) []string {
	var out []string
	named := slices.Clone(a.About)
	for _, l := range a.Lists {
		named = append(named, l.Things...)
	}
	for _, t := range named {
		if _, entry := knowledge.KindOfType(t.Type); entry && !slices.Contains(out, t.ID) {
			out = append(out, t.ID)
		}
	}
	return out
}

// notHere is the same for something the caller may not see and for something that isn't there.
func notHere(near []answers.Thing) string {
	text := "Nothing you can see in Marmot has that name. Say so, and don't answer for something else."
	if len(near) > 0 {
		text += " The user may mean one of these, so ask:" + withIDs(near)
	}
	return text
}

// listWords head the lists of an answer, each with its number.
var listWords = map[string]string{
	answers.ListStops:       "Stop with it",
	answers.ListPartly:      "Lose a part and go on",
	answers.ListParts:       "Its own parts",
	answers.ListIn:          "It is in",
	answers.ListInstalls:    "It installs",
	answers.ListInstalledBy: "Installed by",
	answers.ListNeeds:       "It needs",
	answers.ListNeededBy:    "Need it",
	answers.ListAgents:      "Agents that looked at it",
	answers.ListWatchedBy:   "Dashboards and alert rules that watch it or a part of it",
	answers.ListWatches:     "It watches",
	answers.ListDefinedIn:   "Installed from",
	answers.ListWrittenBy:   "Written by",
	answers.ListPipelines:   "Read into Marmot by the pipelines",
	answers.ListWaitsFirst:  "Installed right after it",
	answers.ListWaitsThen:   "Installed after those",
	answers.ListWaitsFor:    "Installed before it",
	answers.ListCauses:      "Bad results, the furthest upstream",
	answers.ListFailedAfter: "Bad results that followed",
	answers.ListGoing:       "Still running",
	answers.ListWay:         "The path from the first of these, in order",
}

// answerText puts an answer into short plain words. Whatever a source wrote is in quotes.
func answerText(a *answers.Answer) string {
	var b strings.Builder
	if a.Says.Code == answers.SaysWhich {
		fmt.Fprintf(&b, "%s assets have that name and don't belong together. Ask the user which is meant, or ask again with the id of one:", howMany(a.Says.Counts[answers.ListWhich]))
		for _, l := range a.Lists {
			b.WriteString(withIDs(l.Things))
		}
		return b.String() + gapWords(a.NotLooked)
	}
	// The outermost of a family stands for it
	it := named(a.About[0].Name)
	b.WriteString("This is " + thingWords(a.About[0]) + ", id " + oneLine(a.About[0].ID))
	if n := len(a.About) - 1; n > 0 {
		var rest []string
		for _, t := range a.About[1 : min(n, 5)+1] {
			rest = append(rest, thingWords(t))
		}
		fmt.Fprintf(&b, ", together with %d of the same name inside it: %s", n, strings.Join(rest, ", "))
	}
	b.WriteString(".\n" + saysWords(a, it))
	for _, l := range a.Lists {
		words, ok := listWords[l.Code]
		if !ok {
			continue
		}
		if l.Code == answers.ListInstalls && a.Question == answers.Stops {
			words = "Installed by it or from it, and running on if it stops"
		}
		if l.Code == answers.ListNeededBy && a.Question == answers.Why {
			words = "Its readers, who are not the cause"
		}
		fmt.Fprintf(&b, "\n\n%s (%s)", words, howMany(l.Total))
		if len(l.Things) == 0 {
			continue
		}
		if l.Code == answers.ListWay {
			steps := make([]string, len(l.Things))
			for i, t := range l.Things {
				steps[i] = thingWords(t)
			}
			b.WriteString(": " + strings.Join(steps, ", then "))
		} else {
			b.WriteString(":" + grouped(l))
		}
		if more := l.Total.N - len(l.Things); more > 0 || l.Total.More {
			fmt.Fprintf(&b, "\n- and %s not named here", howMany(answers.Count{N: more, More: l.Total.More}))
		}
	}
	b.WriteString(gapWords(a.NotLooked) + knownWords(a.Known))
	for _, n := range a.Next {
		// The other questions about the same thing are in the tool's description already
		if n.About != a.About[0].ID {
			fmt.Fprintf(&b, "\nNext: answer %s", compactJSON(map[string]string{"question": string(n.Question), "about": n.About}))
		}
	}
	return b.String()
}

func saysWords(a *answers.Answer, it string) string {
	n := a.Says.Counts
	switch a.Says.Code {
	case answers.SaysStops:
		text := fmt.Sprintf("If %s stops, %s with it", it, thingsDo(n[answers.ListStops], "stops", "stop"))
		if partly := n[answers.ListPartly]; partly.N > 0 {
			text += " and " + thingsDo(partly, "loses a part and goes on", "lose a part and go on")
		}
		return text + "."
	case answers.SaysStopsNothing:
		return fmt.Sprintf("Nothing that Marmot knows of stops with %s. Whether something else depends on it isn't known.", it)
	case answers.SaysIs:
		return fmt.Sprintf("It needs %s, and %s it.", things(n[answers.ListNeeds]), thingsDo(n[answers.ListNeededBy], "needs", "need"))
	case answers.SaysChangedAt:
		return "Change it through what installs it, named below: a change made to it directly may be undone."
	case answers.SaysWrittenBy:
		return "It is changed in what writes it, named below."
	case answers.SaysNotKnown:
		return "Where it is changed is not known: nothing Marmot has read says what installs or writes it."
	case answers.SaysWaits:
		return fmt.Sprintf("When it is installed, %s for it, and %s for those. That is only the order of an install: they run on without it.", thingsDo(n[answers.ListWaitsFirst], "waits", "wait"), thingsDo(n[answers.ListWaitsThen], "waits", "wait"))
	case answers.SaysWhy:
		return fmt.Sprintf("Upstream of %s, %s. Give that first, with its time and its source's own words, as the likely cause and not a proven one.", it, thingsDo(n[answers.ListCauses], "has a bad result", "have a bad result"))
	case answers.SaysNoCause:
		return fmt.Sprintf("No bad result is known upstream of %s, so the cause isn't known, nor whether there is one. Say that, and don't offer its readers as the cause.", it)
	case answers.SaysWaitsNothing:
		return "Nothing that Marmot knows of waits for it when it is installed."
	}
	return ""
}

// grouped names the things of a list by type and source, which a planted name can't take on.
func grouped(l answers.List) string {
	if l.Code == answers.ListPartly {
		var b strings.Builder
		for _, t := range l.Things {
			of := answers.Count{}
			if t.Of != nil {
				of = *t.Of
			}
			fmt.Fprintf(&b, "\n- %s: loses %d of its %s parts", thingWords(t), t.Lost, howMany(of))
		}
		return b.String()
	}
	if slices.ContainsFunc(l.Things, func(t answers.Thing) bool { return t.Run != nil }) {
		var b strings.Builder
		for _, t := range l.Things {
			fmt.Fprintf(&b, "\n- %s, id %s", thingWords(t), oneLine(t.ID))
			if t.Run == nil {
				continue
			}
			b.WriteString(": " + t.Run.State)
			if t.Run.At != nil {
				on := " on "
				if t.Run.State == answers.RunGoing {
					on = " since "
				}
				b.WriteString(on + t.Run.At.UTC().Format("2006-01-02 15:04 UTC"))
			}
			if t.Run.Error != "" {
				b.WriteString(", and its source says " + named(t.Run.Error))
			}
		}
		return b.String()
	}
	var order []string
	names := map[string][]string{}
	for _, t := range l.Things {
		kind := kindWords(t)
		if names[kind] == nil {
			order = append(order, kind)
		}
		name := named(t.Name)
		if t.Address != "" {
			name += " at " + named(t.Address)
		}
		names[kind] = append(names[kind], name)
	}
	var b strings.Builder
	for _, kind := range order {
		fmt.Fprintf(&b, "\n- %s: %s", kind, strings.Join(names[kind], ", "))
	}
	return b.String()
}

func withIDs(list []answers.Thing) string {
	var b strings.Builder
	for _, t := range list {
		fmt.Fprintf(&b, "\n- %s, id %s", thingWords(t), oneLine(t.ID))
	}
	return b.String()
}

func thingWords(t answers.Thing) string { return named(t.Name) + " (" + kindWords(t) + ")" }

func kindWords(t answers.Thing) string {
	if t.Source == "" {
		return named(t.Type)
	}
	return named(t.Type) + " in " + named(t.Source)
}

// gapWords says what an answer doesn't know, which goes with its numbers.
func gapWords(gaps []answers.NotLooked) string {
	said, left, silent := []string{}, []string{}, []string{}
	for _, g := range gaps {
		switch g.Code {
		case answers.NotOnlyRead:
			said = append(said, "Marmot knows only what it has read.")
		case answers.NotAllSeen:
			said = append(said, "This counts what you may see and what could be read in time.")
		case answers.NotFurther:
			said = append(said, "It stopped at the limit on "+g.At+" that one answer has, so there may be more.")
		case answers.NotFollowed:
			which := "Links of a kind Marmot doesn't know"
			if g.Relation != "" {
				which = "Links called " + named(g.Relation) + ", which Marmot doesn't know,"
			}
			said = append(said, which+" were not followed.")
		case answers.NotLately:
			said = append(said, fmt.Sprintf("%s was last read on %s, longer ago than its schedule allows.", named(g.Source), g.Day))
		case answers.NotAcross:
			said = append(said, "Something here is linked to another source, which was not followed.")
		case answers.NotRuns:
			if g.Source == "" {
				said = append(said, "No source here sends results of its runs.")
			} else {
				silent = append(silent, named(g.Source))
			}
		case answers.NotRecorded:
			left = append(left, g.What)
		}
	}
	if len(silent) > 0 {
		said = append(said, "No result of a run is known here from "+strings.Join(silent, ", ")+".")
	}
	text := "\n\nNot known: " + strings.Join(said, " ")
	if line := unrecordedWords(left); line != "" {
		text += "\n" + line
	}
	return text
}

func knownWords(known []answers.Known) string {
	if len(known) == 0 {
		return ""
	}
	said := make([]string, len(known))
	for i, k := range known {
		if said[i] = "sent to Marmot, last on " + k.Day; k.How == "read" {
			said[i] = named(k.Source) + ", last read on " + k.Day
		}
	}
	return "\nKnown from: " + strings.Join(said, "; ")
}

func howMany(c answers.Count) string {
	switch {
	case c.More && c.N == 0:
		return "an unknown number"
	case c.More:
		return "more than " + strconv.Itoa(c.N)
	}
	return strconv.Itoa(c.N)
}

func things(c answers.Count) string {
	switch {
	case c.N == 1 && !c.More:
		return "1 thing"
	case c.N == 0 && c.More:
		return "an unknown number of things"
	}
	return howMany(c) + " things"
}

// thingsDo is a number of things and what they do.
func thingsDo(c answers.Count, one, many string) string {
	if c.N == 1 && !c.More {
		return things(c) + " " + one
	}
	return things(c) + " " + many
}
