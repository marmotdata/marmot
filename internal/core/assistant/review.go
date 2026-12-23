package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every answer is reviewed before the person reads it. One that gives a figure nothing read holds, claims a change nobody made or names a web address of its own making goes back to the model once, with what is wrong with it. One that still does is not shown: the person reads what Marmot could not do, why and what to do instead. What streams is reviewed too, a sentence at a time, so none of it is on screen in the meantime.

// fault is what is wrong with an answer.
type fault int

const (
	noFault fault = iota
	faultFigures
	faultClaim
	faultAddress
)

// review is what a turn's answers are held to.
type review struct {
	read *evidence
	// asked is what the person wrote, empty in a turn that carries on after a decision.
	asked string
	// aboutData is set when the message asks for something query_data may answer, and queried once a query was tried in the conversation.
	aboutData, queried bool
	// canQuery reports whether there is a query_data to call.
	canQuery bool
	// failure is the last query's error, empty once one succeeds.
	failure string
	// docsRead is set once the turn read the documentation, whose limits and defaults are figures of its own.
	docsRead bool
	// mayChange is set when what fits the message includes a change, and changed once one was made in the turn or asked for.
	mayChange, changed bool
	// changedBefore is set when an earlier turn made a change, which an answer may speak of.
	changedBefore bool
	// withheldBefore is set when the last answer was not shown.
	withheldBefore bool
	address        string
	cards          func() []*QueryCard
	// told is what the model has been told of once.
	told map[fault]bool
}

// strict reports whether every figure is held to what was read, rather than only the large and exact ones.
func (r *review) strict() bool { return r.queried && !r.docsRead || r.aboutData }

func (r *review) currencies() []string {
	var out []string
	for _, card := range r.cards() {
		if c := card.currency(); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// fault is the first thing wrong with an answer, and what the model is told of it.
func (r *review) fault(answer string) (fault, string) {
	if r.claims(answer) {
		return faultClaim, notChanged
	}
	if figures := r.read.invented(answer, r.strict(), r.currencies()); len(figures) > 0 {
		return faultFigures, r.figuresAgain(figures)
	}
	if addresses := r.read.unknownAddresses(answer, r.address); len(addresses) > 0 {
		return faultAddress, fmt.Sprintf("Your answer gives the address %s, which nothing you read holds, so the person has not seen it. Never make up an address. Write the answer again without it, and say where to find the page if you know.", strings.Join(addresses, " and "))
	}
	return noFault, ""
}

// figuresAgain is what the model hears of figures nothing read holds: with a result to read, to use its figures, and without one, to get one or to say it could not.
func (r *review) figuresAgain(figures []string) string {
	if len(r.cards()) > 0 {
		return figuresAgain(figures, r.read.numbers)
	}
	list := strings.Join(figures, " and ")
	switch {
	case r.failure != "":
		return fmt.Sprintf("Your answer gives %s, but no query succeeded, so nothing holds that and the person has not seen it. The last query failed: %s. Put the statement right, with the table and column names fetch gives, and call query_data again. If it cannot be answered, say so and why in one or two sentences, with no figure.", list, r.failure)
	case r.canQuery && r.strict():
		return fmt.Sprintf("Your answer gives %s, which nothing you read holds, so the person has not seen it. Get the figure with query_data, after finding the table with search and reading its columns with fetch. If it cannot be answered, say so and why in one or two sentences, with no figure.", list)
	}
	return fmt.Sprintf("Your answer gives %s, which nothing you read holds, so the person has not seen it. Write it again with only what you read, or look it up first.", list)
}

var (
	// madeByMe is an answer that says in the first person that it made a change.
	madeByMe = regexp.MustCompile(`(?i)\bI(?:(?:'|’)ve| have)?(?: (?:just|now|also|already|successfully))* (?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged|approved|scheduled)\b`)
	// showsOnly is what an answer may say it added without changing anything, such as a link under it.
	showsOnly = regexp.MustCompile(`(?i)^\s+(?:(?:a|an|the|up|out|some|this|that|your)\s+)*(?:\w+\s+)?(?:links?|buttons?|charts?|cards?|filters?|summary|steps|out)\b`)
	// madeByItself is an answer that says a thing was changed, or is changed now.
	madeByItself = regexp.MustCompile(`(?i)\b(?:(?:was|were|has been|have been|is now|are now) (?:successfully )?(?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged|scheduled)|now (?:reads|says|has|shows|belongs|includes)|successfully (?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged)|(?:update|change) (?:is|was) (?:complete|done|successful))\b`)
	// asksToChange is a message that asks for a change rather than about one.
	asksToChange = regexp.MustCompile(`(?i)^\W*(?:(?:please|now|then|ok(?:ay)?|yes|and|also|can you|could you|would you|will you|i want you to|i'd like you to|go ahead and|let's)\b\W*)*(?:add|tag|update|change|mark|create|set|switch|rename|delete|remove|link|assign|save|make|put|pause|unpause|resume|restart|trigger|run|rerun|scale|clear|purge|write|edit|fix|turn|approve|schedule|do|go ahead)\b|^\W*(?:yes|yep|sure|go ahead|do it)\b`)
	// earlier is an answer that places a change before this turn.
	earlier = regexp.MustCompile(`(?i)\b(?:earlier|already|previously|before|last time)\b`)
)

// claims reports whether an answer says a change was made in a turn that made none.
func (r *review) claims(answer string) bool {
	if r.changed || r.changedBefore && (earlier.MatchString(answer) || !asksToChange.MatchString(r.asked)) {
		return false
	}
	text := withoutCode(answer)
	for _, m := range madeByMe.FindAllStringIndex(text, -1) {
		if !showsOnly.MatchString(text[m[1]:]) {
			return true
		}
	}
	if r.asked != "" && !asksToChange.MatchString(r.asked) {
		// The first reply of a turn that might have asked for a change is still sent back once, as someone may ask for one in other words
		return !r.told[faultClaim] && r.mayChange && claimsChange.MatchString(text)
	}
	return madeByItself.MatchString(text) || claimsChange.MatchString(text)
}

var (
	sentenceEnd = regexp.MustCompile(`[.!?:][*_"')\]]*\s|\n`)
	// mayBeWrong is what an unfinished sentence that could turn out wrong holds: a figure, an address or the words a claim is made with.
	mayBeWrong = regexp.MustCompile(`(?i)[\d$£€¥]|https?:|\b(?:I|was|were|been|now|successfully)\b|` + numberWord.String())
)

// gate holds back what streams of one reply until it is known to be right.
type gate struct {
	review *review
	// end is where the last whole sentence reviewed ends, and wrong whether the reply is wrong up to there.
	end   int
	wrong bool
}

// clear is how much of a reply still being written can be shown. A sentence that could yet turn out wrong waits until it is whole, and nothing after one that did is shown.
func (g *gate) clear(partial string) int {
	end := g.end
	for _, m := range sentenceEnd.FindAllStringIndex(partial[g.end:], -1) {
		end = g.end + m[1]
	}
	if end > g.end {
		f, _ := g.review.fault(partial[:end])
		g.end, g.wrong = end, f != noFault
	}
	switch {
	case g.wrong || strings.HasPrefix(strings.TrimSpace(partial), "{"):
		return 0
	case !mayBeWrong.MatchString(partial[end:]):
		return len(partial)
	}
	return end
}

// withheld is what the person reads instead of an answer that was wrong twice, or the answer without the address it made up.
func (r *review) withheld(f fault, answer string) string {
	switch f {
	case faultClaim:
		return "Nothing was changed. The model said that it made a change, but it never asked for one. Ask again and name the thing to change and what it should be."
	case faultAddress:
		return withoutLines(answer, r.read.unknownAddresses(answer, r.address))
	}
	switch {
	case len(r.cards()) > 0:
		return "The query ran, but the answer the model wrote about it gave figures that its result does not hold, so it is not shown. The result itself is below."
	case r.failure != "":
		return fmt.Sprintf("Marmot could not get this figure, because the query failed: %s. %s", r.failure, whatToDo(r.failure))
	case r.aboutData && !r.canQuery:
		return "Marmot could not get this figure, because you have no source here that answers queries. An administrator can let a pipeline's source answer them."
	case r.strict():
		return "Marmot could not get this figure, because the model ran no query that gives it. Ask again and name the table that holds it, or write the query yourself on the Query page."
	}
	return "Marmot could not confirm a figure in the model's answer, so the answer is not shown. Ask again in other words."
}

var (
	noSuchName = regexp.MustCompile(`(?i)does ?n[o']t exist|unknown (?:table|column|identifier)|not found|no such|cannot be resolved|invalid identifier`)
	noAccessTo = regexp.MustCompile(`(?i)permission denied|access denied|not authori[sz]ed|insufficient privileges`)
	noAnswer   = regexp.MustCompile(`(?i)connection|connect:|refused the|timed? ?out|deadline|unreachable|no such host`)
)

// whatToDo is what a person can do about a query's error.
func whatToDo(failure string) string {
	switch {
	case noSuchName.MatchString(failure):
		return "Ask again and name the table or column to use, or write the query yourself on the Query page."
	case noAccessTo.MatchString(failure):
		return "Ask whoever manages the source to let the account Marmot uses read it."
	case noAnswer.MatchString(failure):
		return "Check that the source is running, then ask again."
	}
	return "Ask again in other words, or write the query yourself on the Query page."
}

// withoutLines is text less the sentences that hold one of parts.
func withoutLines(text string, parts []string) string {
	var out strings.Builder
	for line := range strings.Lines(text) {
		start, kept, dropped := 0, "", false
		body := strings.TrimRight(line, "\n")
		ends := append(sentenceEnd.FindAllStringIndex(body, -1), []int{len(body), len(body)})
		for _, m := range ends {
			sentence := body[start:m[1]]
			start = m[1]
			if slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(sentence, p) }) {
				dropped = true
				continue
			}
			kept += sentence
		}
		if dropped && strings.TrimSpace(kept) == "" {
			continue
		}
		out.WriteString(strings.TrimRight(kept, " ") + line[len(body):])
	}
	return strings.TrimSpace(out.String())
}

// ran notes a tool call that ran and what it returned.
func (r *review) ran(call llm.ToolCall, result llm.ToolResult) {
	switch {
	case call.Name == "query_data" && result.IsError:
		// Its error may quote the statement, whose numbers are the model's own
		r.queried, r.failure = true, shortReason(result.Content)
	case call.Name == "query_data":
		r.queried, r.failure = true, ""
		var in struct {
			Statement string `json:"statement"`
		}
		_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // it ran, so it can be read
		// SELECT 12340 reads nothing but the model's own number
		if statementTable.MatchString(in.Statement) {
			r.read.queried(result.Content)
		}
	default:
		r.docsRead = r.docsRead || !result.IsError && (call.Name == toolDocs || call.Name == toolDocsPage)
		r.read.looked(result.Content)
	}
}

var (
	// reasonLead is what stands before a source's own words in an error.
	reasonLead  = regexp.MustCompile(`(?i)^(?:(?:error|query failed|planning statement|executing statement|running statement|reading rows|rpc error|tool call failed|the call failed|\([a-z_]+\)|validating "arguments"|validating root|code: \d+, message)\s*:?\s*)+`)
	reasonCode  = regexp.MustCompile(`\s*\(SQLSTATE [0-9A-Z]+\)`)
	dataTagLine = regexp.MustCompile(`(?m)^\s*</?data[^>\n]*>\s*$`)
)

const maxReasonRunes = 200

// shortReason is why a lookup failed, in the source's own words on one line, without what Marmot adds around them for the model.
func shortReason(text string) string {
	text = dataTagLine.ReplaceAllString(text, "")
	for _, more := range []string{"\n\nExamples:", knownIDsHeading, tableNoteHeading, "\n\nNext:"} {
		text, _, _ = strings.Cut(text, more)
	}
	text = catalogueLine(text)
	for {
		next := reasonLead.ReplaceAllString(text, "")
		if next == text || next == "" {
			break
		}
		text = next
	}
	text = strings.TrimRight(reasonCode.ReplaceAllString(text, ""), " .")
	if utf8.RuneCountInString(text) > maxReasonRunes {
		text = truncate(text, maxReasonRunes)
	}
	return text
}
