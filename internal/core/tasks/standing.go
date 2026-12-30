package tasks

import (
	"regexp"
	"strings"
)

// Telling a standing request from a question, by its words alone: a person who writes "every Monday at 08:00, compare the bookings" wants an agent, and a model with a query tool at hand answers it once and forgets it. It is for English, and it says yes only when a message both says what sets the work off and asks for the work: "how many orders do we get every Monday?" has the time and is a question. Anything it is unsure of is no, which leaves the message to the model as before.

const (
	// standingWork are the verbs that ask for work to be done, as an instruction starts.
	standingWork = `(?:tell|let|show|give|send|email|e-mail|mail|post|message|ping|notify|alert|warn|remind|report|write|list|find|look|check|count|add|sum|total|work|compare|summari[sz]e|explain|say|reply|answer|get|fetch|pull|query|read|review|see|watch|monitor|keep|make|draft|prepare|produce|create|open|tag|run|re-?run|refresh|restart|pause|stop|start|scale|trigger|update|have|put|calculate|measure|record|flag|investigate|describe|identify|verify|confirm|test)`
	// standingSends are those that reach the person, so what follows them is about when to be told.
	standingSends = `(?:tell|let|send|email|e-mail|mail|post|message|ping|notify|alert|warn|remind)`
	// standingAsk is how people lead into an instruction.
	standingAsk   = `(?:(?:please|then|also|just|and|marmot|have marmot|(?:can|could|would|will) you(?: please)?|i(?:'d| would)? (?:want|need|like) (?:you|marmot|it|an agent|something) to|we(?:'d| would)? (?:want|need|like) (?:you|marmot|it|an agent|something) to)[, ]+)*`
	standingDay   = `(?:minute|hour|day|morning|afternoon|evening|night|week|weekday|weekend|month|quarter|monday|tuesday|wednesday|thursday|friday|saturday|sunday)`
	standingWhen  = `(?:(?:every|each) (?:other |single |few |second |working |\d{1,3} |two |three |four |six |ten |fifteen |thirty )?` + standingDay + `s?|(?:once|twice) (?:a|an|per|every) (?:hour|day|week|month)|hourly|daily|nightly|weekly|monthly|on (?:the )?(?:weekdays|weekends|(?:mon|tues|wednes|thurs|fri|satur|sun)days)|(?:mon|tues|wednes|thurs|fri|satur|sun)days|(?:on )?the (?:first|last|\d{1,2}(?:st|nd|rd|th))(?: (?:working )?day)? of (?:the|each|every) month)`
	standingTime  = `(?:[01]?\d|2[0-3])(?::[0-5]\d)?\s?(?:am|pm|a\.m\.|p\.m\.|o'clock|utc)?`
	standingHour  = `(?:(?:half past|quarter past|quarter to) )?(?:one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)(?: o'clock| am| pm)?(?: in the (?:morning|afternoon|evening))?`
	standingClock = `(?:at|by|around|before|after|from) (?:` + standingHour + `|` + standingTime + `|noon|midnight|midday)`
	// standingHappens are the present forms of what starts an agent. The past ones ask about something that has happened.
	standingHappens = `(?:fails?|fires?|breaks?|changes?|appears?|crash(?:es)?|goes (?:down|wrong)|is down|is unhealthy|finish(?:es)?|completes?|calls?|sends?|posts?|arrives?|comes in|come in|turns up|shows up|gets? (?:created|added|deleted|removed|dropped)|(?:is|are) (?:created|added|deleted|removed|dropped|received|raised))`
	// standingCalls says that a system calls a webhook, now or soon, and standingThen leads from that into the work.
	standingCalls = ` (?:(?:will|is going to|are going to|is about to|is set up to|can|should) (?:send|post|call|hit|ping|notify)|(?:sends|posts|calls|hits|pings)|'ll (?:send|post|call|hit|ping))\b[^?]*\b(?:webhook|request|alert)s?\b`
	standingThen  = `(?:(?:whenever|when|as soon as|every time|each time|any ?time|once|after) (?:it|that|this|one) (?:does|happens|arrives),? |(?:whenever|when|as soon as|every time|each time|any ?time|once|after|for (?:each|every)|on (?:each|every)|with (?:each|every))\b[^,?]{0,80}, ?)`
	standingOn    = `(?:whenever|when|if|as soon as|every time|each time|once|after)`
)

var (
	standingLead = regexp.MustCompile(`^` + standingAsk + `(?:` + standingClock + `,? )?` + standingWhen + `(?: ` + standingClock + `)?(?: (?:in|on) (?:the )?[a-z/]{2,20})?(?: utc)?[,:]? (?:` + standingAsk + standingWork + `|(?:i|we)(?:'d| would) like|(?:i|we) want)\b`)
	// standingTail is an instruction that ends with when: with a time of day, or one that reaches the person at that time.
	standingTail  = regexp.MustCompile(`^` + standingAsk + standingWork + `\b[^?]*\b(?:` + standingWhen + `,? ` + standingClock + `|` + standingClock + `,? ` + standingWhen + `)\W*$`)
	standingTold  = regexp.MustCompile(`^` + standingAsk + standingSends + ` (?:me|us|it|them|the team|#\S+|to \S+)\b(?: know)?(?:[^?]{0,20}\b` + standingWhen + `\b|[^?]{0,20}\b(?:whenever|when|if|as soon as|every time|each time) (?P<what>[^,?.]{2,80}?) ` + standingHappens + `\b)`)
	standingWatch = regexp.MustCompile(`^` + standingAsk + `(?:check|watch|monitor|keep an eye on|send|email|post|remind|refresh|run|re-?run)\b[^?]*\b` + standingWhen + `\W*$`)
	standingEvent = regexp.MustCompile(`^(?:` + standingAsk + `)` + standingOn + ` (?P<what>[^,?.]{2,80}?) ` + standingHappens + `\b[^?.]{0,120}?(?:, ?|: ?| then | )` + standingAsk + standingWork + `\b`)
	standingPress = regexp.MustCompile(`^` + standingAsk + `(?:(?:i|we)(?:'d| would)? (?:want|need|like)|give (?:me|us)|make(?: me| us)?|create|add|build|set up|draft) (?:to (?:have|be able to) )?(?:an? |some)?(?:[a-z]+ ){0,2}?(?:button\b|(?:something|thing|one) (?:that |which )?(?:i|we|anyone|people|the team) can (?:press|run|start|trigger|push|hit)\b|(?:one|single)[- ](?:click|press|tap) (?:way|report|check|list|action)\b|agent (?:that|to|which|who|for)\b)`)
	standingTap   = regexp.MustCompile(`^` + standingAsk + `(?:i|we)(?:'d| would)? (?:want|need|like) to (?:be able to )?(?:just )?(?:press|push|tap|hit) (?:something|a button|one button|one thing)\b`)
	// standingWill says that a system is going to call, and standingDo is the work asked for in the sentence after it.
	standingWill = regexp.MustCompile(`^[^?]{2,80}?` + standingCalls + `[^?]*$`)
	standingDo   = regexp.MustCompile(`^` + standingAsk + `(?:` + standingThen + `)?` + standingAsk + standingWork + `\b[^?]*$`)
	// standingWillDo is both in one sentence.
	standingWillDo = regexp.MustCompile(`^[^?]{2,80}?` + standingCalls + `[^?]*?(?:[,;:]| -| \x{2013}| \x{2014}| and) ?(?:and |so )?` + standingThen + standingAsk + standingWork + `\b[^?]*$`)
	// standingAgain is work for each time what the sentence before it told of happens.
	standingAgain = regexp.MustCompile(`^` + standingAsk + `(?:whenever|every time|each time|any ?time) (?:it|this|that|one|they|these|those) (?:(?:does|do|happens?),? |(?:does|do|happens?|comes? (?:in|up)|arrives?|turns? up|calls?|occurs?)\b[^?,]{0,40}, ?)` + standingAsk + standingWork + `\b[^?]*$`)
	// countedAs is a rule for how to count, which corrects an answer and asks for no work.
	countedAs = regexp.MustCompile(`\b(?:it|them|that|those|this|these) (?:as|to|from|with|out|twice|once)\b|\binstead\b`)
	// notStanding is what makes the rest no request for an agent: a span of time that is over, a question of how or which, and work that points back at something said before.
	notStanding = regexp.MustCompile(`\b(?:how (?:do|does|can|could|would|should|to)|what (?:happens|would happen)|why (?:do|does|did|is|are)|(?:every|each) (?:day|week|month|hour|quarter|night|morning) (?:last|this|in|since|of|between|during|from|over|for)|(?:mon|tues|wednes|thurs|fri|satur|sun)days? (?:last|this|in|since|between|during|over)|(?:last|past) (?:week|month|year|quarter)'?s? (?:every|each))\b`)
	pointsBack  = regexp.MustCompile(`^(?:it|this|that|these|those|they|you|i|we|he|she|there)\b`)
	workBack    = regexp.MustCompile(`^` + standingAsk + `(?:do|run|send|make|have|tell|show|give|email|post|check|repeat)(?: me| us)? (?:it|this|that|these|those|them|the same)\b`)
)

// StandingRequest reports whether text asks for work to be done every so often, whenever something happens or at the press of a button, all of it in the one message.
func StandingRequest(text string) bool {
	text = strings.NewReplacer("\u2019", "'", "\u2018", "'", "\u201c", `"`, "\u201d", `"`).Replace(strings.ToLower(text))
	sentences := standingSentences(text)
	for i, sentence := range sentences {
		if notStanding.MatchString(sentence) || workBack.MatchString(sentence) {
			continue
		}
		if standingPress.MatchString(sentence) || standingTap.MatchString(sentence) {
			return true
		}
		if standingWillDo.MatchString(sentence) || i > 0 && !strings.HasSuffix(sentences[i-1], "?") && !countedAs.MatchString(sentence) &&
			(standingWill.MatchString(sentences[i-1]) && standingDo.MatchString(sentence) || standingAgain.MatchString(sentence)) {
			return true
		}
		if strings.HasSuffix(sentence, "?") && !politeAsk.MatchString(sentence) {
			continue
		}
		sentence = strings.TrimRight(sentence, "?!. ")
		if standingLead.MatchString(sentence) || standingTail.MatchString(sentence) || standingWatch.MatchString(sentence) {
			return true
		}
		for _, re := range []*regexp.Regexp{standingTold, standingEvent} {
			m := re.FindStringSubmatch(sentence)
			if m != nil && !pointsBack.MatchString(m[re.SubexpIndex("what")]) {
				return true
			}
		}
	}
	return false
}

var (
	politeAsk    = regexp.MustCompile(`\b(?:can|could|would|will) you\b`)
	sentenceEnds = regexp.MustCompile(`[.?!]+(?:\s+|$)|\n+`)
)

// standingSentences are the sentences of a message, each with what ends it. A clock's "a.m. " ends none.
func standingSentences(text string) []string {
	text = strings.NewReplacer("a.m.", "am", "p.m.", "pm").Replace(text)
	var out []string
	for text != "" {
		end := len(text)
		if at := sentenceEnds.FindStringIndex(text); at != nil {
			end = at[1]
		}
		if s := strings.Join(strings.Fields(text[:end]), " "); s != "" {
			out = append(out, s)
		}
		text = text[end:]
	}
	return out
}
