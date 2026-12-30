package tasks

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Whose clock the times in a description are on. A person means their own unless they name a place or a zone beside the time, and then a schedule keeps to that one. It is read before the model is asked, which is then told of that zone alone, so there is nothing for it to convert.

// zonePlaces are places and zones people name that are not the name of a time zone themselves.
var zonePlaces = map[string]string{
	"eastern": "America/New_York", "us eastern": "America/New_York", "east coast": "America/New_York", "washington": "America/New_York", "boston": "America/New_York", "atlanta": "America/New_York", "miami": "America/New_York", "philadelphia": "America/New_York", "nyc": "America/New_York", "ny": "America/New_York", "ohio": "America/New_York", "new jersey": "America/New_York", "massachusetts": "America/New_York",
	"central": "America/Chicago", "us central": "America/Chicago", "dallas": "America/Chicago", "houston": "America/Chicago", "austin": "America/Chicago", "texas": "America/Chicago", "illinois": "America/Chicago",
	"mountain": "America/Denver", "us mountain": "America/Denver", "colorado": "America/Denver", "arizona": "America/Phoenix",
	"pacific": "America/Los_Angeles", "us pacific": "America/Los_Angeles", "west coast": "America/Los_Angeles", "seattle": "America/Los_Angeles", "san francisco": "America/Los_Angeles", "portland": "America/Los_Angeles", "san diego": "America/Los_Angeles", "l.a.": "America/Los_Angeles", "california": "America/Los_Angeles",
	"mexico": "America/Mexico_City", "montreal": "America/Toronto", "ottawa": "America/Toronto", "calgary": "America/Edmonton", "rio": "America/Sao_Paulo", "rio de janeiro": "America/Sao_Paulo",
	"uk": "Europe/London", "british": "Europe/London", "england": "Europe/London", "manchester": "Europe/London", "edinburgh": "Europe/London", "ireland": "Europe/Dublin", "irish": "Europe/Dublin",
	"central european": "Europe/Berlin", "german": "Europe/Berlin", "germany": "Europe/Berlin", "munich": "Europe/Berlin", "hamburg": "Europe/Berlin", "frankfurt": "Europe/Berlin", "cologne": "Europe/Berlin", "french": "Europe/Paris", "france": "Europe/Paris", "lyon": "Europe/Paris",
	"dutch": "Europe/Amsterdam", "nederland": "Europe/Amsterdam", "deutsch": "Europe/Berlin", "netherlands": "Europe/Amsterdam", "the netherlands": "Europe/Amsterdam", "rotterdam": "Europe/Amsterdam", "spain": "Europe/Madrid", "lisboa": "Europe/Lisbon", "portugal": "Europe/Lisbon", "barcelona": "Europe/Madrid", "italy": "Europe/Rome", "milan": "Europe/Rome", "geneva": "Europe/Zurich", "switzerland": "Europe/Zurich", "swiss": "Europe/Zurich",
	"sweden": "Europe/Stockholm", "norway": "Europe/Oslo", "denmark": "Europe/Copenhagen", "finland": "Europe/Helsinki", "poland": "Europe/Warsaw", "greece": "Europe/Athens", "turkey": "Europe/Istanbul", "kiev": "Europe/Kyiv",
	"india": "Asia/Kolkata", "indian": "Asia/Kolkata", "mumbai": "Asia/Kolkata", "delhi": "Asia/Kolkata", "new delhi": "Asia/Kolkata", "bangalore": "Asia/Kolkata", "bengaluru": "Asia/Kolkata", "chennai": "Asia/Kolkata", "hyderabad": "Asia/Kolkata", "pune": "Asia/Kolkata",
	"china": "Asia/Shanghai", "beijing": "Asia/Shanghai", "shenzhen": "Asia/Shanghai", "japan": "Asia/Tokyo", "osaka": "Asia/Tokyo", "korea": "Asia/Seoul", "abu dhabi": "Asia/Dubai", "israel": "Asia/Jerusalem", "tel aviv": "Asia/Jerusalem", "hanoi": "Asia/Ho_Chi_Minh", "hongkong": "Asia/Hong_Kong",
	"canberra": "Australia/Sydney", "new zealand": "Pacific/Auckland", "wellington": "Pacific/Auckland", "cape town": "Africa/Johannesburg", "joburg": "Africa/Johannesburg", "south africa": "Africa/Johannesburg", "hawaii": "Pacific/Honolulu",
}

// zoneLetters are the short names of zones.
var zoneLetters = map[string]string{
	"utc": "UTC", "gmt": "UTC", "bst": "Europe/London", "cet": "Europe/Berlin", "cest": "Europe/Berlin", "eet": "Europe/Helsinki", "eest": "Europe/Helsinki",
	"et": "America/New_York", "est": "America/New_York", "edt": "America/New_York", "ct": "America/Chicago", "cst": "America/Chicago", "cdt": "America/Chicago",
	"mt": "America/Denver", "mst": "America/Denver", "mdt": "America/Denver", "pt": "America/Los_Angeles", "pst": "America/Los_Angeles", "pdt": "America/Los_Angeles",
	"ist": "Asia/Kolkata", "jst": "Asia/Tokyo", "kst": "Asia/Seoul", "sgt": "Asia/Singapore", "hkt": "Asia/Hong_Kong", "aest": "Australia/Sydney", "aedt": "Australia/Sydney", "nzst": "Pacific/Auckland", "nzdt": "Pacific/Auckland", "msk": "Europe/Moscow",
}

const (
	// clockWord is a time of day as people write one. A number alone is one only after "at" and the like, as "10 CT scans" are no time.
	clockWord = `(?:(?:(?:at|@) ?)?(?:\d{1,2}(?:[:.h][0-5]\d)?\s?(?:am|pm|a\.m\.|p\.m\.|o'clock|uhr)|\d{1,2}[:h][0-5]\d|(?:[01]\d|2[0-3])[0-5]\d(?: ?h(?:rs|ours))?|noon|midday|midnight)|(?:(?:at|@|past|to|\d{1,2} ?(?:to|until|-|\x{2013})) ?)(?:\d{1,2}h?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve))(?: (?:in the (?:morning|afternoon|evening)|at night))?`
	placeWord = `[\p{L}'.\-]+`
)

var (
	// placeTime matches the words before "time", as in "Toronto time" and "Central European Summer Time".
	placeTime = regexp.MustCompile(`(?i)((?:` + placeWord + ` ){0,3}` + placeWord + `) time(?:[ -]?zone)?(?:$|[^\p{L}\d])`)
	// timePlace matches a place straight after a time, where nothing follows it that it could belong to, as "Toronto sales" would.
	timePlace = regexp.MustCompile(`(?i)(?:^|[^\p{L}\d:.])` + clockWord + ` \(?(?:in )?((?:` + placeWord + ` ){0,2}?` + placeWord + `)\)?(?:$|\s*[,.;:!?\n)]|\s+(?:every|each|on|then|daily|please|time|and (?:again|then|at|\d))\b)`)
	// alsoAt comes before a second time that is when it runs too.
	alsoAt = regexp.MustCompile(`(?i)\band(?: again| then| also)?$`)
	// hourOf matches how other languages say it: hora de Madrid, horário de Lisboa, heure de Paris, ora di Roma.
	hourOf = regexp.MustCompile(`(?i)\b(?:hora|horário|heure|ora)s? (?:locale? )?(?:de|do|da|di|d')\s?((?:` + placeWord + ` ){0,2}` + placeWord + `)`)
	// placeZeit matches how Dutch and German say it: Amsterdamse tijd, Berliner Zeit.
	placeZeit = regexp.MustCompile(`(?i)((?:\p{L}+ )?\p{L}{4,}?)(?:se|er|e) (?:tijd|zeit)(?:$|[^\p{L}\d])`)
	// timeLetters matches the short name of a zone straight after a time, with any hours it adds.
	timeLetters = regexp.MustCompile(`(?i)(?:^|[^\p{L}\d:.])` + clockWord + `\s?\(?([a-z]{2,4})(?:\s?([+-]\d{1,2})(?::?(\d\d))?)?(?:$|[^\p{L}\d+\-:])`)
	// bareLetters matches a number with the short name of a zone and nothing it could count, as in "every day 9 ET". CT and MT are left out, as 10 MT is a weight.
	bareLetters = regexp.MustCompile(`(?:^|\s)\d{1,2} ?([A-Z]{2,4})(?:$|\s*[,.;:!?\n)]|\s+(?:every|each|on|daily|please)\b)`)
	// utcPlus is a zone by its hours from UTC, which says the same wherever it stands.
	utcPlus = regexp.MustCompile(`(?i)\b(?:utc|gmt)\s?([+-]\d{1,2})(?::?([0-5]\d))?(?:$|[^\d:])`)
	// zoneName is a zone by its own name, as Asia/Tokyo.
	zoneName = regexp.MustCompile(`\b(?:Europe|America|Asia|Australia|Africa|Pacific|Atlantic|Indian)/[A-Z]\w+(?:/[A-Z]\w+)?\b`)
	// lettersFirst matches the short name of a zone right before a time.
	lettersFirst = regexp.MustCompile(`(?:^|[^\p{L}\d])([A-Z]{3,4}),? (?i:` + clockWord + `)`)
	// zulu matches 0600Z.
	zulu = regexp.MustCompile(`(?:^|[^\p{L}\d:.])\d{1,2}:?[0-5]\d ?Z\b`)
	// unknownTime matches a time with a name for its clock.
	unknownTime = regexp.MustCompile(clockWord + ` ((?:\p{Lu}\p{L}+ ){1,3})[Tt]ime\b`)
	// dataTime are the words before a place that make its time one in the data, where another time says when it runs.
	dataTime  = regexp.MustCompile(`(?i)\b(?:before|after|since|until|till|between|by)\s+` + clockWord + ` \(?(?:in )?(?:` + placeWord + ` ){0,3}$`)
	ownTime   = regexp.MustCompile(`(?i)\b(?:my|our) (?:own |local )?time\b`)
	afterNoon = regexp.MustCompile(`(?i)(?:am|pm|a\.m\.|p\.m\.|\bat \d{1,2}(?::\d\d)?)\s?\(?$`)
	// timeThings are what a time can be part of the name of, as in "Toronto time sheets".
	timeThings = regexp.MustCompile(`(?i)^ time (?:series|sheets?|slots?|tables?|stamps?|cards?|entries|logs?|tracking|spent|off|per|to|lost|saved)\b`)
	kindOfTime = regexp.MustCompile(`(?i) (?:standard|summer|daylight|daylight savings?|winter|local)$`)
	// notPlaces are the names of time zones that are words of their own before "time".
	notPlaces = []string{"easter", "christmas", "wake", "midway", "reunion", "north", "south", "west"}
)

// wordLetters are the short names that are words in some languages, which in small letters count only after am, pm or an English "at".
var wordLetters = []string{"et", "est", "ct", "mt", "pt", "ist", "eet"}

// partOffsets are the zones that are always hours and a part from UTC.
var partOffsets = map[string]string{"+3:30": "Asia/Tehran", "+4:30": "Asia/Kabul", "+5:30": "Asia/Kolkata", "+5:45": "Asia/Kathmandu", "+6:30": "Asia/Yangon", "+9:30": "Australia/Darwin"}

// plainLetters takes the accents off the names of places, as time zones are named without them.
var plainLetters = strings.NewReplacer("á", "a", "à", "a", "ã", "a", "ä", "a", "é", "e", "è", "e", "í", "i", "ó", "o", "ô", "o", "ö", "o", "ú", "u", "ü", "u", "ñ", "n", "ç", "c")

// ownZone stands for the zone of the person who writes, where they say "my time".
const ownZone = "own"

// zoneOf is the time zone of a place, empty for what is none.
func zoneOf(typed string) string {
	typed = strings.TrimSuffix(typed, "'s")
	place := typed
	// Written small it is an article in more than one language
	if strings.TrimSpace(place) == "LA" {
		return "America/Los_Angeles"
	}
	place = plainLetters.Replace(strings.ToLower(strings.TrimSpace(kindOfTime.ReplaceAllString(strings.TrimSpace(place), ""))))
	if z := zonePlaces[place]; z != "" {
		return z
	}
	if z := zoneLetters[place]; z != "" && len(place) > 2 {
		return z
	}
	if strings.Contains(place, "/") {
		zone, _, err := readZone(strings.TrimSpace(typed))
		if err != nil {
			return ""
		}
		return zone
	}
	if len(place) < 4 || slices.Contains(notPlaces, place) || strings.ContainsAny(place, ".'") {
		return ""
	}
	words := strings.Fields(place)
	for i, w := range words {
		if w == "of" || w == "es" {
			continue
		}
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	for _, area := range []string{"Europe", "America", "Asia", "Australia", "Africa", "Pacific", "Atlantic", "Indian"} {
		if zone, _, err := readZone(area + "/" + strings.Join(words, "_")); err == nil {
			return zone
		}
	}
	return ""
}

// zonesIn are the time zones text names beside a time, in the order it does.
func zonesIn(text string) []string {
	text = unwantedZone.ReplaceAllString(strings.ReplaceAll(text, "\u2019", "'"), " ")
	type found struct {
		at   int
		zone string
	}
	var all []found
	// place is the zone of the longest place at the end, or at the start, of some words
	place := func(words string, fromEnd bool) string {
		f := strings.Fields(words)
		for n := len(f); n > 0; n-- {
			part := f[:n]
			if fromEnd {
				part = f[len(f)-n:]
			}
			if z := zoneOf(strings.Join(part, " ")); z != "" {
				return z
			}
		}
		return ""
	}
	several := len(clockTimes(strings.ToLower(text))) > 1
	for _, m := range placeTime.FindAllStringSubmatchIndex(text, -1) {
		if z := place(text[m[2]:m[3]], true); z != "" && !timeThings.MatchString(text[m[3]:]) && !(several && dataTime.MatchString(text[:m[3]]+" ")) {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range timePlace.FindAllStringSubmatchIndex(text, -1) {
		// A place where something happens at a second time, as in "at 8am list flights landing at noon in Dubai"
		if strings.Contains(text[m[0]:m[2]], " in ") && len(clockTimes(strings.ToLower(text[:m[0]]))) > 0 && !alsoAt.MatchString(text[:m[0]]) {
			continue
		}
		if z := zoneOf(text[m[2]:m[3]]); z != "" && !(several && dataTime.MatchString(text[:m[3]]+" ")) {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range placeZeit.FindAllStringSubmatchIndex(text, -1) {
		if z := place(text[m[2]:m[3]], true); z != "" {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range hourOf.FindAllStringSubmatchIndex(text, -1) {
		if z := place(text[m[2]:m[3]], false); z != "" {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range timeLetters.FindAllStringSubmatchIndex(text, -1) {
		letters := text[m[2]:m[3]]
		short := strings.ToLower(letters)
		z := zoneLetters[short]
		if z == "" || letters != strings.ToUpper(letters) && slices.Contains(wordLetters, short) && !afterNoon.MatchString(text[:m[2]]) {
			continue
		}
		if m[4] >= 0 && z == "UTC" {
			part := ""
			if m[6] >= 0 {
				part = text[m[6]:m[7]]
			}
			z = utcOffset(text[m[4]:m[5]], part)
		}
		if z != "" {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range lettersFirst.FindAllStringSubmatchIndex(text, -1) {
		if z := zoneLetters[strings.ToLower(text[m[2]:m[3]])]; z != "" {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range bareLetters.FindAllStringSubmatchIndex(text, -1) {
		if z := zoneLetters[strings.ToLower(text[m[2]:m[3]])]; z != "" && z != "America/Chicago" && z != "America/Denver" {
			all = append(all, found{m[2], z})
		}
	}
	for _, m := range utcPlus.FindAllStringSubmatchIndex(text, -1) {
		part := ""
		if m[4] >= 0 {
			part = text[m[4]:m[5]]
		}
		if z := utcOffset(text[m[2]:m[3]], part); z != "" {
			all = append(all, found{m[0], z})
		}
	}
	for _, m := range zoneName.FindAllStringIndex(text, -1) {
		if z := zoneOf(text[m[0]:m[1]]); z != "" {
			all = append(all, found{m[0], z})
		}
	}
	for _, m := range zulu.FindAllStringIndex(text, -1) {
		all = append(all, found{m[0], "UTC"})
	}
	for _, m := range ownTime.FindAllStringIndex(text, -1) {
		all = append(all, found{m[0], ownZone})
	}
	slices.SortStableFunc(all, func(a, b found) int { return a.at - b.at })
	var out []string
	for _, f := range all {
		if !slices.Contains(out, f.zone) {
			out = append(out, f.zone)
		}
	}
	return out
}

// unwantedZone is a zone someone gives up, as in "not UTC".
var unwantedZone = regexp.MustCompile(`(?i)\b(?:instead of|rather than|not)(?: in)? (?:` + placeWord + ` ){0,2}?(?:time|utc|gmt)\b`)

// utcOffset is the zone that is always so many hours from UTC, empty where there is none.
func utcOffset(hours, part string) string {
	n := strings.TrimLeft(hours[1:], "0")
	if part != "" && part != "00" {
		return partOffsets[hours[:1]+n+":"+part]
	}
	if n == "" {
		return "UTC"
	}
	sign := map[byte]string{'+': "-", '-': "+"}[hours[0]]
	zone, _, err := readZone("Etc/GMT" + sign + n)
	if err != nil {
		return ""
	}
	return zone
}

// draftZone is the time zone a draft's times are on, and the other places whose time the person gave: one they newly name, else any they name, else that of the agent they change, else their own.
func draftZone(in DraftInput) (string, []string) {
	if zone := answeredZone(in); zone != "" {
		return zone, nil
	}
	named := zonesIn(in.Description + "\n" + in.Guidance)
	zone := in.TimeZone
	if in.Current != nil {
		was := zonesIn(in.Current.Prompt)
		if fresh := slices.DeleteFunc(slices.Clone(named), func(z string) bool { return slices.Contains(was, z) }); len(fresh) > 0 {
			named = fresh
		} else {
			// What it was saved with holds what the words said then
			named = nil
		}
		if in.Current.Trigger.TimeZone != "" {
			zone = in.Current.Trigger.TimeZone
		}
	}
	if len(named) == 0 {
		return zone, nil
	}
	for i, z := range named {
		switch {
		case z == ownZone:
			named[i] = in.TimeZone
		case z == "Asia/Kolkata" && slices.Contains([]string{"Europe/Dublin", "Asia/Jerusalem"}, in.TimeZone) && !indian.MatchString(in.Description+in.Guidance):
			// IST is Irish and Israeli time as well
			named[i] = in.TimeZone
		}
	}
	if slices.Contains(named, in.TimeZone) {
		return named[0], nil
	}
	return named[0], named[1:]
}

var indian = regexp.MustCompile(`(?i)\b(?:india\w*|kolkata|calcutta|mumbai|delhi|bangalore|bengaluru|chennai|hyderabad|pune)\b`)

// unknownZone is the name someone gave a clock that Marmot does not know, empty when there is none.
func unknownZone(text string) string {
	for _, m := range unknownTime.FindAllStringSubmatch(text, -1) {
		if name := strings.TrimSpace(m[1]); len(zonesIn(m[0])) == 0 && !slices.Contains([]string{"Local", "My", "Our"}, name) {
			return name
		}
	}
	return ""
}
