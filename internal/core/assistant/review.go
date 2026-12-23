package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every answer is reviewed before the person reads it. One that gives a figure nothing read holds, claims a change nobody made or names a web address of its own making goes back to the model once, with what is wrong with it. After that, a claim of a change that is still there is not shown, an address goes with its sentence, and a figure is shown with a line under the answer that says Marmot could not trace it: this check withheld more right answers than wrong ones. Only where no query worked (nothingBehind) does the person read why there is no figure instead. What streams is reviewed too, a sentence at a time, so nothing that goes back is on screen in the meantime.

// fault is what is wrong with an answer.
type fault int

const (
	noFault fault = iota
	faultFigures
	faultClaim
	faultAddress
	faultQuery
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
	// worked is set once a query of the turn succeeded.
	worked bool
	// docsRead is set once the turn read the documentation, whose limits and defaults are figures of its own.
	docsRead bool
	// mayChange is set when what fits the message includes a change, and changed once one was made in the turn or asked for.
	mayChange, changed bool
	// offered is set once the person has a button to a page, or gets one with this reply.
	offered bool
	// changedBefore is set when an earlier turn made a change, which an answer may speak of.
	changedBefore bool
	// withheldBefore is set when the last answer was not shown.
	withheldBefore bool
	address        string
	cards          func() []*QueryCard
	// told is what the model has been told of once.
	told map[fault]bool
	// nonce is the conversation's data tag, which what comes from the catalogue or the data is given to the model in.
	nonce string
	// unread is every table the person can query with its columns, or empty when there are too many to list.
	unread func() string
	// listed is set once the model was given that list beside a search that found nothing.
	listed bool
	// doubted is the statement an answer was sent back for by each doubt about it, and asks how many answers were.
	doubted map[string]string
	asks    int
	// last is set once the turn has no room left for another lookup, so an answer is not sent back for its query.
	last bool
}

// tell notes that the model is told what is wrong with an answer.
func (r *review) tell(f fault, answer string) {
	if f == faultFigures {
		r.read.refused = append(r.read.refused, r.invented(answer)...)
	}
	if f != faultQuery {
		r.told[f] = true
		return
	}
	if r.doubted == nil {
		r.doubted = map[string]string{}
	}
	card, doubts := r.doubts(answer)
	for _, d := range doubts {
		log.Debug().Str("doubt", d.kind()).Msg("Sent an answer back for the query behind it")
		r.doubted[d.key] = card.Statement
	}
	r.asks++
}

// doubts are the query an answer rests on and what is probably wrong with it that no answer was sent back for yet. A model that runs another query and leaves one of two mistakes in it hears of that one again, and one that gives its answer again is taken at its word.
func (r *review) doubts(answer string) (*QueryCard, []doubt) {
	if r.last || r.asks >= maxAsksAgain {
		return nil, nil
	}
	cards := r.cards()
	card := restsOn(cards, answer)
	if card == nil && len(cards) > 0 && !cannotTell.MatchString(answer) {
		card = cards[len(cards)-1]
	}
	if card == nil {
		return nil, nil
	}
	return card, slices.DeleteFunc(card.doubts(), func(d doubt) bool { return d.besideOnly() || r.doubted[d.key] == card.Statement })
}

// stoodBy is the answer a model gave before it was asked to check the query behind it, with that query's card. A model that stands by its query writes its answer again to Marmot, which asked, as in "The query was right as it stands": the first was written to the person, and says the same.
type stoodBy struct {
	text string
	card *QueryCard
}

func (s *stoodBy) keep(answer string, cards []*QueryCard) {
	if card := answersFrom(cards, answer); s.text == "" || card != s.card {
		s.text, s.card = answer, card
	}
}

// over is the first answer when the one given after the check rests on the same query and holds everything the first said, its figures and what it put in bold, and otherwise the answer as it is: one that changed, took something back or gives a number the first did not, such as a day it now says is counted too, is the one to read.
func (s *stoodBy) over(answer string, cards []*QueryCard) string {
	if s.text == "" || answersFrom(cards, answer) != s.card {
		return answer
	}
	figures := answerFigures(s.text)
	given := numbersIn(figureText(answer))
	for _, f := range figures {
		if !f.grounded(given) {
			return answer
		}
	}
	bold := boldText.FindAllStringSubmatch(s.text, -1)
	for _, b := range bold {
		if !strings.Contains(strings.ToLower(answer), strings.ToLower(strings.Trim(b[1], " .,:"))) {
			return answer
		}
	}
	if len(figures) == 0 && len(bold) == 0 {
		return answer
	}
	before := numbersIn(s.text)
	if slices.ContainsFunc(numbersIn(answer), func(n float64) bool { return !slices.Contains(before, n) }) {
		return answer
	}
	return s.text
}

var boldText = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)

// answersFrom is the card an answer rests on, or the last when it gives none of any card's figures.
func answersFrom(cards []*QueryCard, answer string) *QueryCard {
	if card := restsOn(cards, answer); card != nil || len(cards) == 0 {
		return card
	}
	return cards[len(cards)-1]
}

// wantsFigure reports whether the message asks for a figure at all, in the data or in Marmot itself.
func (r *review) wantsFigure() bool {
	return r.aboutData || figureQuestion.MatchString(r.asked) && !sizeShaped(r.asked)
}

// tablesInstead is every table with its columns, for beside the first search of a data question that found nothing: gpt-oss searched eleven times for "did not attend" and "medicine sales" before it read the table that has them.
func (r *review) tablesInstead(call llm.ToolCall, result llm.ToolResult) string {
	if r.listed || call.Name != "search" || !r.wantsFigure() || !r.canQuery || r.queried || r.unread == nil || !strings.Contains(result.Content, "Nothing in Marmot matches") {
		return ""
	}
	r.listed = true
	tables := r.unread()
	if tables == "" {
		return ""
	}
	return "\n\nThese are all the tables you can query, with their columns. Read the one that may hold it with fetch instead of searching again:\n" + llm.WrapData(r.nonce, tables)
}

// strict reports whether every figure is held to what was read, rather than only the large and exact ones.
func (r *review) strict() bool { return r.queried && !r.docsRead || r.aboutData }

// invented are the figures of an answer that nothing read holds.
func (r *review) invented(answer string) []string {
	return r.read.invented(answer, r.strict(), r.currencies())
}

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
	if !r.told[faultFigures] || r.nothingBehind() {
		if figures := r.invented(answer); len(figures) > 0 {
			return faultFigures, r.figuresAgain(figures)
		}
	}
	if addresses := r.read.unknownAddresses(answer, r.address); len(addresses) > 0 {
		return faultAddress, fmt.Sprintf("Your answer gives the address %s, which nothing you read holds, so the person has not seen it. Never make up an address. Write the answer again without it, and say where to find the page if you know.", strings.Join(addresses, " and "))
	}
	if _, doubts := r.doubts(answer); len(doubts) > 0 {
		notes := make([]string, 0, len(doubts))
		for _, d := range doubts {
			notes = append(notes, "- "+d.note)
		}
		return faultQuery, "The person has not seen your answer yet, because the query behind it may not ask what they asked:\n" + llm.WrapData(r.nonce, strings.Join(notes, "\n")) + "\nPut it right with query_data and answer from the new result. If the query was right as it is, give your answer again."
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
	madeByMe = regexp.MustCompile(`(?i)\bI(?:(?:'|’)ve| have)?(?: (?:just|now|also|already|successfully))* (?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|archived|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged|approved|scheduled)\b`)
	// showsOnly is what an answer may say it added without changing anything, such as a link under it.
	showsOnly = regexp.MustCompile(`(?i)^\s+(?:(?:a|an|the|up|out|some|this|that|your)\s+)*(?:\w+\s+)?(?:links?|buttons?|charts?|cards?|filters?|summary|steps|out)\b`)
	// madeByItself is an answer that says a thing was changed, or is changed now.
	madeByItself = regexp.MustCompile(`(?i)\b(?:(?:was|were|has been|have been|is now|are now) (?:successfully )?(?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|archived|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged|scheduled)|now (?:reads|says|has|shows|belongs|includes)|successfully (?:added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|archived|removed|linked|assigned|saved|paused|resumed|restarted|triggered|scaled|cleared|purged)|(?:update|change) (?:is|was) (?:complete|done|successful))\b`)
	// asksToChange is a message that asks for a change rather than about one.
	asksToChange = regexp.MustCompile(`(?i)^\W*(?:(?:please|now|then|ok(?:ay)?|yes|and|also|can you|could you|would you|will you|i want you to|i'd like you to|go ahead and|let's)\b\W*)*(?:add|tag|update|change|mark|create|set|switch|rename|delete|archive|remove|link|assign|save|make|put|pause|unpause|resume|restart|trigger|run|rerun|scale|clear|purge|write|edit|fix|turn|approve|schedule|do|go ahead)\b|^\W*(?:yes|yep|sure|go ahead|do it)\b`)
	// myQuery is what follows a change to the model's own working.
	myQuery = regexp.MustCompile(`(?i)^\s+my\s+(?:\w+\s+)?(?:query|figure|calculation|answer)\b`)
	// addsButton is an answer that says it added a button, from the words that say so.
	addsButton = regexp.MustCompile(`(?i)^[^.!?\n]*?\badded\s+(?:an?|the)\s+(?:\w+\s+)?buttons?\b`)
	// clauseStart is what a clause begins after: a word that joins two, or any mark but those inside words and around bold ones.
	clauseStart = regexp.MustCompile(`(?i)[^\pL\pN \t'’*_` + "`" + `-]|\s-+\s|\b(?:and|but|so|as|that|because|since|then|now)\b`)
	// noChange is the start of a clause that says a change was made to nothing. A verb or an exception in it makes it say something else.
	noChange = regexp.MustCompile(`(?i)^[\s*_-]*(?:far\s+)?(?:nothing|none|neither|no\s+\pL)`)
	notOnly  = regexp.MustCompile(`(?i)\b(?:other|except|apart|besides|beyond|aside|only|is|are|was|were|has|have|had|\pL+ed)\b`)
	// onlyIf is the start of a clause about what might be.
	onlyIf = regexp.MustCompile(`(?i)\b(?:unless|if|whether|until)\b`)
	// earlier is an answer that places a change before this turn.
	earlier = regexp.MustCompile(`(?i)\b(?:earlier|already|previously|before|last time)\b`)
)

// claims reports whether an answer says a change was made in a turn that made none.
func (r *review) claims(answer string) bool {
	if r.changed || r.changedBefore && (earlier.MatchString(answer) || !asksToChange.MatchString(r.asked)) {
		return false
	}
	text := withoutCode(answer)
	// rest is the answer without what it says of its own working and of a button the person really has
	var rest strings.Builder
	at := 0
	for _, m := range madeByMe.FindAllStringIndex(text, -1) {
		mine := myQuery.MatchString(text[m[1]:])
		if !mine && !showsOnly.MatchString(text[m[1]:]) {
			return true
		}
		if mine || r.offered && addsButton.MatchString(text[m[0]:]) {
			rest.WriteString(text[at:m[0]])
			at = m[1]
		}
	}
	rest.WriteString(text[at:])
	text = rest.String()
	if r.asked != "" && !asksToChange.MatchString(r.asked) {
		// The first reply of a turn that might have asked for a change is still sent back once, as someone may ask for one in other words
		return !r.told[faultClaim] && r.mayChange && says(text, claimsChange)
	}
	return says(text, madeByItself) || says(text, claimsChange)
}

// says reports whether a clause of text matches change, and is neither about nothing, as "nothing has been changed" is, nor about what might be.
func says(text string, change *regexp.Regexp) bool {
	return slices.ContainsFunc(change.FindAllStringIndex(text, -1), func(m []int) bool {
		clause := text[:m[0]]
		if at := clauseStart.FindAllStringIndex(clause, -1); len(at) > 0 {
			clause = clause[at[len(at)-1][1]:]
		}
		return !onlyIf.MatchString(clause) && (!noChange.MatchString(clause) || notOnly.MatchString(clause))
	})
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
		g.end, g.wrong = end, f != noFault || g.review.plainMoney(partial[:end]) != partial[:end]
	}
	switch {
	case g.wrong || strings.HasPrefix(strings.TrimSpace(partial), "{"):
		return 0
	case !mayBeWrong.MatchString(partial[end:]):
		return len(partial)
	}
	return end
}

// measureQuestion is a question for a figure that names what is measured and not that it wants a number.
var measureQuestion = regexp.MustCompile(`(?i)\bwhat(?:'s|’s|\s+(?:is|are|was|were))\b.*\b(?:revenue|turnover|sales|costs?|spend|spending|profits?|margins?|income|rate|balance)\b`)

// nothingBehind reports whether the message is for a figure from the data, no query of the turn worked and nothing else that was read gives figures to work one out from. A figure nothing holds is then the model's own, and there is no query for the person to check it with.
func (r *review) nothingBehind() bool {
	return !r.worked && !r.read.workable && (r.aboutData || r.failure != "" && (r.wantsFigure() || measureQuestion.MatchString(r.asked)))
}

// noFigure is what the person reads then in place of the answer.
func (r *review) noFigure() string {
	why, then := "the model ran no query for it", "ask again and name the table that holds it"
	switch {
	case r.failure != "":
		why, then = "the query failed ("+strings.TrimRight(r.failure, ". ")+")", whatToDo(r.failure)
	case !r.canQuery:
		why, then = "none of your sources answers queries", "ask an administrator to turn that on for the pipeline that brings the data in"
	}
	return fmt.Sprintf("Marmot could not get this figure because %s, so %s.", why, then)
}

var (
	noSuchName = regexp.MustCompile(`(?i)does ?n[o']t exist|unknown (?:table|column|identifier|expression)|not found|no such|cannot be resolved|invalid identifier`)
	noAccessTo = regexp.MustCompile(`(?i)permission denied|access denied|not authori[sz]ed|insufficient privileges`)
	noAnswer   = regexp.MustCompile(`(?i)connection|connect:|refused the|timed? ?out|deadline|unreachable|no such host`)
)

// whatToDo is what a person can do about a query's error.
func whatToDo(failure string) string {
	switch {
	case noAnswer.MatchString(failure):
		return "check that the source is running and ask again"
	case noAccessTo.MatchString(failure):
		return "ask whoever manages the source to let Marmot read it"
	case noSuchName.MatchString(failure):
		return "ask again and name the table or column to use"
	}
	return "ask again in other words"
}

// claimWithheld is what the person reads instead of an answer that said twice that it made a change nobody made.
const claimWithheld = "Nothing was changed. The model said that it made a change, but it never asked for one. Ask again and name the thing to change and what it should be."

// maxNamed is how many figures the line under an answer names.
const maxNamed = 5

// untraced is the line under an answer that names the figures in it that nothing read holds.
func untraced(figures []string) string {
	var named []string
	for _, f := range figures {
		if !slices.Contains(named, f) {
			named = append(named, f)
		}
	}
	it := "it"
	if len(named) > 1 {
		it = "them"
	}
	if more := len(named) - maxNamed; more > 0 {
		named = append(named[:maxNamed], fmt.Sprintf("%d more", more))
	}
	list := named[len(named)-1]
	if len(named) > 1 {
		list = strings.Join(named[:len(named)-1], ", ") + " and " + list
	}
	return fmt.Sprintf("Marmot could not trace %s to anything it read, so check %s before you use %s.", list, it, it)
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
		own := numbersIn(string(call.Input))
		r.read.numbers = append(r.read.numbers, slices.DeleteFunc(numbersIn(r.failure), func(n float64) bool { return slices.Contains(own, n) })...)
	case call.Name == "query_data":
		r.queried, r.worked, r.failure = true, true, ""
		var in struct {
			Statement string `json:"statement"`
		}
		_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // it ran, so it can be read
		// SELECT 12340 reads nothing but the model's own number
		if statementTable.MatchString(in.Statement) {
			r.read.queried(result.Content)
		}
		r.read.sources.WriteString(currencySources(in.Statement, result.Content))
	default:
		docs := call.Name == toolDocs || call.Name == toolDocsPage
		r.docsRead = r.docsRead || !result.IsError && docs
		if !docs {
			r.read.sources.WriteString(result.Content + "\n")
		}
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
