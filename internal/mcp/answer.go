package mcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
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

const answerDescription = `Marmot's own count for one asset: what stops if it does (stops), what it is part of, needs and is needed by (what), where to change it (where_changed), what installs after it (waits). Use it for how many and what breaks, and repeat its numbers and what it says isn't known. It can't say what changed lately.`

type AnswerInput struct {
	Question string `json:"question" jsonschema:"stops, what, where_changed or waits"`
	About    string `json:"about" jsonschema:"Asset ID, MRN or exact name"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Names per list, default 20, at most 500"`
}

// AnswerOutput has the numbers beside the words, which are all a client needs that shows only the structured part.
type AnswerOutput struct {
	Counts map[string]answers.Count `json:"counts"`
	Text   string                   `json:"text"`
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
		return toolError(codeInvalidArgument, "question must be stops, what, where_changed or waits."), AnswerOutput{}, nil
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
	return textResult(text), AnswerOutput{Counts: a.Says.Counts, Text: text}, nil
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
	answers.ListDefinedIn:   "Installed from",
	answers.ListWrittenBy:   "Written by",
	answers.ListPipelines:   "Read into Marmot by the pipelines",
	answers.ListWaitsFirst:  "Installed right after it",
	answers.ListWaitsThen:   "Installed after those",
	answers.ListWaitsFor:    "Installed before it",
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
		fmt.Fprintf(&b, "\n\n%s (%s)", words, howMany(l.Total))
		if len(l.Things) == 0 {
			continue
		}
		b.WriteString(":" + grouped(l))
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
	said, unrecorded := []string{}, []string{}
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
		case answers.NotRecorded:
			unrecorded = append(unrecorded, g.What)
		}
	}
	text := "\n\nNot known: " + strings.Join(said, " ")
	if line := unrecordedWords(unrecorded); line != "" {
		text += "\n" + line
	}
	return text
}

var unrecordedNames = map[string]string{
	answers.WatchedBy:  "dashboards and alerts that watch it",
	answers.ReachedAt:  "hostnames and routes that lead to it",
	answers.CalledBy:   "apps that call it",
	answers.UsedBy:     "jobs, apps and dashboards that use it, unless another source names them",
	answers.DeployedTo: "what is built or deployed from it",
}

// unrecordedWords says what the source of a thing doesn't tell Marmot, since a model that finds nothing about it says that there is none.
func unrecordedWords(what []string) string {
	if len(what) == 0 {
		return ""
	}
	names := make([]string, len(what))
	for i, w := range what {
		names[i] = unrecordedNames[w]
	}
	return "Marmot doesn't record these, so say unknown and not none: " + strings.Join(names, "; ") + "."
}

// unrecordedOf is the same line for a card and for lineage.
func unrecordedOf(a *asset.Asset) string {
	return unrecordedWords(answers.Unrecorded(a.Providers, a.Type))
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
