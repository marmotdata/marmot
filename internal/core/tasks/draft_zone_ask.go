package tasks

import (
	"regexp"
	"slices"
	"strings"
)

// Words that name a clock Marmot cannot read: a place it does not know, a misspelt one, "HQ time". The draft asks whose clock is meant instead of taking the person's own without a word.

// askZone and askZoneAgain are the questions. Neither says a time or a place, as they come back with the answer and are read again.
const (
	askZone      = "Which city's clock should it run on?"
	askZoneAgain = "Marmot does not know that place. Which big city keeps the same hours?"
)

const (
	// looseClock is a time as carelessly as people write one. It counts only with a clock named right after it.
	looseClock = `(?:^|[^\p{L}\d:.])\d{1,4}(?:[:.h]\d\d)?\s?(?:am|pm|a\.m\.|p\.m\.|ish|hrs?|hours?|h|o'clock|uhr|noon|midday|midnight)?`
	// whenFiller are words that can stand between a time and whose clock it is on.
	whenFiller = `(?:[\s,(]+(?:in|at|on|of|the|over|clock|hour|hours|and|every|each|all|early|morning|mornings|mornin|afternoon|evening|evenings|night|day|days|daily|weekday|weekdays|weekend|weekends|week|working|sharp|'s|middags|ochtends|avonds|morgens|abends|no|(?:mon|tues?|wed(?:nes)?|thu(?:rs)?|fri|sat(?:ur)?|sun)(?:days?)?)){0,6}`
)

var (
	strangeTime = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+((?:` + placeWord + ` ){0,2}?` + placeWord + `) time\b( (?:in|at|for|of) (?:our|the|their)\b)?`)
	timeFirst   = regexp.MustCompile(`(?i)(?:^|[^\p{L}'])(` + placeWord + `) time[\s,:]+(?:at )?` + clockWord)
	strangeIn   = regexp.MustCompile(`(?i:` + looseClock + whenFiller + `[\s,(]+(?:in|at|en|em|à)) ((?:(?:our|the) )?\p{Lu}[\p{L}'\-]+)(?: (\p{L}+))?`)
	// placeNext is what stands right after a time, which may be a place without a word that says so.
	placeNext   = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+(` + placeWord + `(?: ` + placeWord + `){0,2})`)
	strangeZeit = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+(?:\p{L}+ )?(\p{L}{3,}(?:se|er)) (?:tijd|zeit)(?:$|[^\p{L}\d])`)
	strangeHora = regexp.MustCompile(`(?i)` + looseClock + `[\s,(]+(?:\p{L}+ )?(?:(?:hora|horário|heure|ora) (?:locale? )?(?:de|do|da|di|d')\s?|czasu |по )(\p{L}{3,})`)
	strangeHan  = regexp.MustCompile(`[時时点點시분분]\s?[(（]?[\p{Han}\p{Katakana}\p{Hangul}]{2,}\s?(?:時間|时间|時間|시간)`)
	// strangeLetters are capitals after a time with nothing after them that they could belong to.
	strangeLetters = regexp.MustCompile(looseClock + `\s?\(?([A-Z]{2,5})(?:$|\s*[,.;:!?\n)]|\s+(?:every|each|on|daily|please)\b)`)
	whereSomeoneIs = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+where(?:ver)? (?:the |our |my |their )?(?:` + placeWord + ` ){1,4}?(?:is|are|sits?|lives?|works?)\b`)
	// plainTimes are the words that make "time" a thing or a moment and not a clock.
	plainTimes = regexp.MustCompile(`(?i)^(?:a|an|any|arrival|at|average|avg|best|boot|build|check|closing|completion|compute|cook|cpu|creation|cycle|dead|delivery|departure|down|dwell|each|end|event|every|execution|extra|finish|first|free|full|half|how|idle|in|ingest|job|landing|last|lead|load|local|long|lunch|little|less|mean|median|more|much|my|next|no|of|on|one|opening|our|over|part|peak|per|prep|process|processing|query|queue|real|refresh|render|response|right|run|running|runtime|same|second|session|ship|shipping|some|start|sync|that|the|this|total|transit|travel|turnaround|up|update|wait|waiting|which|work|working)$`)
	// kept are the things a place can be the name of, where something is posted or stored.
	kept = regexp.MustCompile(`(?i)^(?:channel|folder|schema|table|tables|database|bucket|sheet|dashboard|report|workspace|repo|project|group|thread)$`)
	// notStrange are capitals and names after a time that are no clock.
	notStrange = regexp.MustCompile(`(?i)^(?:am|pm|slack|teams|discord|email|marmot|production|staging|english|jan|january|feb|february|march|april|may|june|july|aug|august|sept?|september|oct|october|nov|november|dec|december|(?:mon|tues|wednes|thurs|fri|satur|sun)days?)$`)
)

// strangeZone reports whether text names a clock beside a time that Marmot cannot read. It is asked only of text that names none it can.
func (c *draftCatalogue) strangeZone(text string) bool {
	text = unwantedZone.ReplaceAllString(strings.ReplaceAll(text, "\u2019", "'"), " ")
	for _, m := range strangeTime.FindAllStringSubmatchIndex(text, -1) {
		words := strings.Fields(text[m[2]:m[3]])
		last := words[len(words)-1]
		if strings.EqualFold(last, "local") && m[4] >= 0 {
			return true
		}
		if !plainTimes.MatchString(last) && !timeThings.MatchString(text[m[3]:]) {
			return true
		}
	}
	for _, m := range strangeIn.FindAllStringSubmatch(text, -1) {
		name := strings.TrimPrefix(strings.TrimPrefix(m[1], "our "), "the ")
		if !notStrange.MatchString(name) && !kept.MatchString(m[2]) && !slices.ContainsFunc(c.toolKeys(), func(key string) bool {
			source, _, _ := strings.Cut(key, "\x00")
			return strings.EqualFold(source, name)
		}) {
			return true
		}
	}
	for _, m := range timeFirst.FindAllStringSubmatch(text, -1) {
		if !plainTimes.MatchString(m[1]) {
			return true
		}
	}
	for _, m := range placeNext.FindAllStringSubmatchIndex(text, -1) {
		// "the Austin office" and "the Tokyo sales" are what the task is about
		if strings.HasSuffix(strings.ToLower(text[:m[2]]), "the ") {
			continue
		}
		words := strings.Fields(text[m[2]:m[3]])
		for n := len(words); n > 0; n-- {
			if zoneOf(strings.Join(words[:n], " ")) != "" && (n == len(words) || !kept.MatchString(words[n])) {
				return true
			}
		}
	}
	for _, m := range strangeLetters.FindAllStringSubmatch(text, -1) {
		if !notStrange.MatchString(m[1]) {
			return true
		}
	}
	return strangeZeit.MatchString(text) || strangeHora.MatchString(text) || strangeHan.MatchString(text) || whereSomeoneIs.MatchString(text)
}

// zoneQuestion asks whose clock is meant, with the clocks of the places the words name and the person's own to pick from.
func zoneQuestion(in DraftInput, own string) proposedQuestion {
	q := proposedQuestion{Question: askZone}
	if strings.Contains(in.Guidance, askZone) {
		q.Question = askZoneAgain
		return q
	}
	words := strings.FieldsFunc(in.Description, func(r rune) bool { return strings.ContainsRune(" \t\n,;:!?()", r) })
	for i := range words {
		for n := min(3, len(words)-i); n > 0; n-- {
			if z := zoneOf(strings.TrimSuffix(strings.Join(words[i:i+n], " "), ".")); z != "" && !slices.Contains(q.Options, zoneWords(z)) {
				q.Options = append(q.Options, zoneWords(z))
				break
			}
		}
	}
	if own := zoneWords(own); !slices.Contains(q.Options, own) {
		q.Options = append(q.Options, own)
	}
	return q
}

// answeredZone is the zone the person gave when asked, empty when they were not or named no place Marmot knows.
func answeredZone(in DraftInput) string {
	for _, q := range []string{askZoneAgain, askZone} {
		_, answer, ok := strings.Cut(in.Guidance, q)
		if !ok {
			continue
		}
		answer, _, _ = strings.Cut(strings.TrimSpace(answer), "\n")
		if strings.EqualFold(answer, zoneWords(in.TimeZone)) {
			return in.TimeZone
		}
		if zones := zonesIn(answer); len(zones) > 0 && zones[0] != ownZone {
			return zones[0]
		}
		words := strings.Fields(strings.Trim(answer, ". "))
		for i := range words {
			for n := len(words) - i; n > 0; n-- {
				if z := zoneOf(strings.Trim(strings.Join(words[i:i+n], " "), ".,")); z != "" {
					return z
				}
			}
		}
	}
	return ""
}
