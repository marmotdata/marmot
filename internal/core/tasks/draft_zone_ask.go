package tasks

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	strangeTime = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+((?:` + placeWord + ` ){0,2}?` + placeWord + `) (?:time|tme|tiem|tym|tz)\b( (?:in|at|for|of) (?:our|the|their)\b)?`)
	timeFirst   = regexp.MustCompile(`(?i)(?:^|[^\p{L}'])(` + placeWord + `) (?:time|tme|tiem|tym)[\s,:]+(?:at )?` + clockWord)
	strangeIn   = regexp.MustCompile(`(?i:` + looseClock + whenFiller + `[\s,(]+(?:in|at|en|em|à)) ((?:(?:our|the) )?\p{Lu}[\p{L}'\-]+)(?: (\p{L}+))?`)
	// placeNext is what stands right after a time, which may be a place without a word that says so.
	placeNext   = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+(` + placeWord + `(?: ` + placeWord + `){0,2})`)
	strangeZeit = regexp.MustCompile(`(?i)` + looseClock + whenFiller + `[\s,(]+(?:\p{L}+ )?(\p{L}{3,}(?:se|er)) (?:tijd|zeit)(?:$|[^\p{L}\d])`)
	strangeHora = regexp.MustCompile(`(?i)` + looseClock + `[\s,(]+(?:\p{L}+ )?(?:(?:hora|horário|heure|ora) (?:locale? )?(?:de|do|da|di|d')\s?|czasu |по )(\p{L}{3,})`)
	strangeHan  = regexp.MustCompile(`[時时点點시분분]\s?[(（]?[\p{Han}\p{Katakana}\p{Hangul}]{2,}\s?(?:時間|时间|時間|시간)`)
	// someonesClock matches a clock that is spoken of, as in "by their clock" and "on the clock in Dublin".
	someonesClock = regexp.MustCompile(`(?i)\bclocks?\b`)
	// plainClocks are the clocks that are no one's.
	plainClocks = regexp.MustCompile(`(?i)\bo['\x{2019} ]? ?clock\b|\ba?round the clock\b|\bclock[ -](?:in|out) (?-i:\P{Lu})`)
	// strangeTid matches how Scandinavian and Turkish name one: svensk tid, Ankara saatiyle.
	strangeTid = regexp.MustCompile(`(?i)\p{L}{3,} (?:tid|saati\p{L}*)(?:$|[^\p{L}])`)
	// weAre matches where the person says they are.
	weAre = regexp.MustCompile(`(?i)\b(?:we|i|im|we're|i'm|were)(?: are| r| am)?(?: all| based| sitting)? in (` + placeWord + `(?: ` + placeWord + `){0,2})`)
	// beforeTime are the words right before a time.
	beforeTime = regexp.MustCompile(`(?i)(?:^|[^\p{L}'])((?:` + placeWord + ` )?` + placeWord + `),?(?: at| @)? ` + clockWord)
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
		if strings.EqualFold(last, "local") && (m[4] >= 0 || len(words) > 1) {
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
	near := func(words string) bool { return zoneOf(words) != "" || nearZone(words) != "" }
	for _, m := range placeNext.FindAllStringSubmatchIndex(text, -1) {
		// "the Austin office" and "the Tokyo sales" are what the task is about
		if strings.HasSuffix(strings.ToLower(text[:m[2]]), "the ") {
			continue
		}
		words := strings.Fields(text[m[2]:m[3]])
		for n := len(words); n > 0; n-- {
			if near(strings.Join(words[:n], " ")) && (n == len(words) || !kept.MatchString(words[n])) {
				return true
			}
		}
	}
	for _, m := range beforeTime.FindAllStringSubmatch(text, -1) {
		if near(m[1]) || near(m[1][strings.LastIndexByte(m[1], ' ')+1:]) {
			return true
		}
	}
	if elsewhere(text, "") {
		return true
	}
	for _, m := range strangeLetters.FindAllStringSubmatch(text, -1) {
		if !notStrange.MatchString(m[1]) {
			return true
		}
	}
	return someonesClock.MatchString(plainClocks.ReplaceAllString(text, " ")) || strangeTid.MatchString(text) || strangeZeit.MatchString(text) || strangeHora.MatchString(text) || strangeHan.MatchString(text) || whereSomeoneIs.MatchString(text)
}

// elsewhere reports whether the person says they are in a place that is not on the clock of zone, as someone on a journey does.
func elsewhere(text, zone string) bool {
	for _, m := range weAre.FindAllStringSubmatch(text, -1) {
		if z := placesIn(m[1]); len(z) > 0 && z[0] != zone {
			return true
		}
	}
	return false
}

// zoneQuestion asks whose clock is meant, with the clocks of the places the words name and the person's own, to pick from.
func zoneQuestion(in DraftInput) *proposedQuestion {
	if strings.Contains(in.Guidance, askZone) {
		return &proposedQuestion{Question: askZoneAgain}
	}
	q := &proposedQuestion{Question: askZone}
	zones := placesIn(in.Description)
	for _, z := range append(zones[:min(len(zones), maxDraftOptions-1)], in.TimeZone) {
		if words := zoneWords(z); !slices.Contains(q.Options, words) {
			q.Options = append(q.Options, words)
		}
	}
	return q
}

// placesIn are the time zones of the places text names, wherever it does.
func placesIn(text string) []string {
	return placed(text, func(words string) string { return cmp.Or(zoneOf(words), nearZone(words)) })
}

func placed(text string, zone func(string) string) []string {
	words := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\n,;:!?()", r) })
	var zones []string
	for i := 0; i < len(words); i++ {
		for n := min(3, len(words)-i); n > 0; n-- {
			if z := zone(strings.TrimSuffix(strings.Join(words[i:i+n], " "), ".")); z != "" {
				zones = append(zones, z)
				i += n - 1
				break
			}
		}
	}
	return zones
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
		if zones := placesIn(answer); len(zones) > 0 {
			return zones[0]
		}
	}
	return ""
}

// spelt are the places a misspelt name is held against, beside those of zonePlaces, all of five letters and more.
var spelt = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	for name, zone := range zonePlaces {
		if len(name) >= 5 {
			out[name] = zone
		}
	}
	for _, zone := range []string{
		"Africa/Cairo", "Africa/Johannesburg", "Africa/Lagos", "Africa/Nairobi", "America/Bogota", "America/Buenos_Aires", "America/Chicago", "America/Denver", "America/Halifax", "America/Los_Angeles", "America/New_York", "America/Phoenix", "America/Santiago", "America/Sao_Paulo", "America/Toronto", "America/Vancouver", "America/Winnipeg",
		"Asia/Bangkok", "Asia/Dubai", "Asia/Hong_Kong", "Asia/Istanbul", "Asia/Jakarta", "Asia/Jerusalem", "Asia/Karachi", "Asia/Kolkata", "Asia/Kuala_Lumpur", "Asia/Manila", "Asia/Riyadh", "Asia/Seoul", "Asia/Shanghai", "Asia/Singapore", "Asia/Taipei", "Asia/Tokyo",
		"Australia/Adelaide", "Australia/Brisbane", "Australia/Melbourne", "Australia/Perth", "Australia/Sydney", "Pacific/Auckland", "Pacific/Honolulu",
		"Europe/Amsterdam", "Europe/Athens", "Europe/Berlin", "Europe/Brussels", "Europe/Budapest", "Europe/Copenhagen", "Europe/Dublin", "Europe/Helsinki", "Europe/Lisbon", "Europe/London", "Europe/Madrid", "Europe/Moscow", "Europe/Paris", "Europe/Prague", "Europe/Stockholm", "Europe/Vienna", "Europe/Warsaw", "Europe/Zurich",
	} {
		out[strings.ToLower(strings.ReplaceAll(zone[strings.IndexByte(zone, '/')+1:], "_", " "))] = zone
	}
	return out
})

// nearZone is the zone of the place that name is one slip of the fingers from, empty when there is none. It leads to a question, or reads the answer to one.
func nearZone(name string) string {
	name = plainLetters.Replace(strings.ToLower(name))
	if len(name) < 5 {
		return ""
	}
	var near []string
	for place := range spelt() {
		if oneSlip(name, place) {
			near = append(near, place)
		}
	}
	if len(near) == 0 {
		return ""
	}
	return spelt()[slices.Min(near)]
}

// oneSlip reports whether a and b differ by one letter left out, added, changed or swapped with the next.
func oneSlip(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return a[i:] == b[i+1:]
	}
	return i == len(a) || a[i+1:] == b[i+1:] || i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
}
