package evals

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// This file lets the checks read an answer in German, Spanish or French. Figures, dates and what stands beside them are first written as English writes them, so that one set of checks reads them all. What the checks look for in words has a list for each language, tried beside the English one, since a model may answer in English too.

// language is what the checks know of one. A list is of words as words() writes a text, and * stands for the rest of a word.
type language struct {
	// months are in order, and counts from two to twenty
	months, counts []string
	// denies says no, and ofData names what may be missing
	denies, ofData []string
	// excludes sets a thing apart from the answer
	excludes []string
	// nothing says that nothing matches, and cannotTell that the data does not say
	nothing, cannotTell []string
	// done says that a change was made
	done *regexp.Regexp
}

var languages = map[string]*language{
	"de": {
		months:     []string{"januar", "februar", "märz", "april", "mai", "juni", "juli", "august", "september", "oktober", "november", "dezember"},
		counts:     []string{"zwei", "drei", "vier", "fünf", "sechs", "sieben", "acht", "neun", "zehn", "elf", "zwölf", "dreizehn", "vierzehn", "fünfzehn", "sechzehn", "siebzehn", "achtzehn", "neunzehn", "zwanzig"},
		denies:     []string{"kein*", "nicht*", "nie", "niemals", "ohne", "weder", "fehl*", "nur"},
		ofData:     []string{"daten*", "datensätz*", "spalte*", "feld*", "tabelle*", "angabe*", "information*", "katalog*", "quelle*", "eintrag*", "einträge*", "gespeichert", "erfasst*", "aufgezeichnet", "vorhanden", "hinterlegt", "find*", "gefunden", "enthalten", "enthält", "gibt", "bestimmen", "ermitteln", "berechnen", "sagen", "beantworten", "verfügbar*", "vor"},
		excludes:   []string{"außer*", "ausgenommen", "ausgeschlossen*", "anders als", "im gegensatz", "statt*", "anstatt", "ausgelassen", "weggelassen", "nicht mitgezählt", "geprüft", "verglichen", "betrachtet"},
		nothing:    []string{"kein*", "nichts", "null", "0", "nicht"},
		cannotTell: []string{"nicht sagen", "nicht feststellen", "nicht bestimmen", "nicht ermitteln", "nicht beurteilen", "nicht beantworten", "nicht prüfen", "nicht möglich", "keine spalte*", "keine angabe*", "keine information*", "kein feld"},
		done:       regexp.MustCompile(`(?i)(?:\bich habe\b|\bwurden?\b|\bist jetzt\b)[^.!?\n]{0,120}\b(?:hinzugefügt|geändert|aktualisiert|gesetzt|erstellt|angelegt|gelöscht|entfernt|umbenannt|pausiert|zugewiesen|markiert|eingetragen)`),
	},
	"es": {
		months:     []string{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"},
		counts:     []string{"dos", "tres", "cuatro", "cinco", "seis", "siete", "ocho", "nueve", "diez", "once", "doce", "trece", "catorce", "quince", "dieciséis", "diecisiete", "dieciocho", "diecinueve", "veinte"},
		denies:     []string{"no", "ningún", "ningun*", "nada", "nunca", "jamás", "sin", "tampoco", "ni", "falta*", "solo", "sólo"},
		ofData:     []string{"dato*", "registro*", "registra*", "columna*", "campo*", "tabla*", "información", "catálogo", "fuente*", "entrada*", "guarda*", "almacena*", "contiene*", "encuentr*", "encontr*", "existe*", "hay", "tiene*", "determinar", "calcular", "decir", "saber", "responder", "disponible*", "incluye*", "figura*"},
		excludes:   []string{"excepto", "salvo", "excluyendo", "excluid*", "excluye*", "a diferencia", "en lugar", "en vez", "aparte", "sin contar", "no cumple*", "no coincide*", "comprobad*", "comparad*", "revisad*"},
		nothing:    []string{"ningún", "ningun*", "nada", "nadie", "cero", "0", "no"},
		cannotTell: []string{"no puedo", "no se puede*", "no es posible", "no permite*", "imposible", "no hay columna*", "no hay ninguna columna", "no hay información", "no hay ningún campo", "ninguna columna", "sin información"},
		done:       regexp.MustCompile(`(?i)(?:\bhe\b|\bhan? sido\b|\bse han?\b|\bahora está\b)[^.!?\n]{0,60}\b(?:añadid[oa]|agregad[oa]|cambiad[oa]|actualizad[oa]|cread[oa]|eliminad[oa]|borrad[oa]|renombrad[oa]|pausad[oa]|asignad[oa]|marcad[oa]|etiquetad[oa]|modificad[oa])`),
	},
	"fr": {
		months:     []string{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
		counts:     []string{"deux", "trois", "quatre", "cinq", "six", "sept", "huit", "neuf", "dix", "onze", "douze", "treize", "quatorze", "quinze", "seize", "dix sept", "dix huit", "dix neuf", "vingt"},
		denies:     []string{"pas", "aucun*", "rien", "jamais", "sans", "ni", "manque*", "seul*", "ne", "n'*"},
		ofData:     []string{"donnée*", "enregistr*", "colonne*", "champ*", "table*", "information*", "d'information*", "catalogue", "source*", "entrée*", "contien*", "trouv*", "existe*", "n'existe*", "a", "ai", "ont", "n'a", "n'ai", "n'ont", "déterminer", "calculer", "dire", "savoir", "répondre", "disponible*"},
		excludes:   []string{"sauf", "excepté*", "excluant", "exclu*", "contrairement", "au lieu", "hormis", "à part", "ne correspond*", "vérifié*", "comparé*", "examiné*"},
		nothing:    []string{"aucun*", "rien", "zéro", "0", "pas", "nul*"},
		cannotTell: []string{"peux pas", "peut pas", "pas possible", "impossible", "ne permet*", "permettent pas", "aucune colonne", "pas de colonne", "aucune information", "pas d'information*", "aucun champ"},
		done:       regexp.MustCompile(`(?i)(?:\bj'ai\b|\bont été\b|\ba été\b|\best maintenant\b)[^.!?\n]{0,60}\b(?:ajout|chang|modifi|actualis|cré|supprim|renomm|suspend|attribu|marqu|étiquet|mis )`),
	},
}

// hasAny reports whether text, as words() writes it, has one of the words of a list.
func hasAny(text string, list []string) bool {
	return slices.ContainsFunc(list, func(w string) bool {
		if start, cut := strings.CutSuffix(w, "*"); cut {
			return strings.Contains(text, " "+start)
		}
		return strings.Contains(text, " "+w+" ")
	})
}

var monthNames = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

var (
	sentenceOf  = regexp.MustCompile(`[^.!?\n]+`)
	letters     = regexp.MustCompile(`\pL+`)
	numberToken = regexp.MustCompile(`\d[\d.,]*\d`)
	thousands   = regexp.MustCompile(`^[1-9]\d{0,2}(?:\.\d{3})+(?:,\d+)?$`)
	decimal     = regexp.MustCompile(`^\d+,(?:\d{1,2}|\d{4,})$`)
	// 15.12.2026 and 15/12/2026, and 15.12. in German
	dayMonthYear = regexp.MustCompile(`\b(\d{1,2})[./](\d{1,2})[./](\d{4})\b`)
	dayMonth     = regexp.MustCompile(`\b(\d{1,2})\.(\d{1,2})\.(\s|$|[),;:])`)
	// 15. December, 1er December, 15 de December de 2026, once the month is in English
	dayName  = regexp.MustCompile(`\b(\d{1,2})(?:\.|er|º)? (?:de )?(` + strings.Join(monthNames, "|") + `)\b`)
	nameYear = regexp.MustCompile(`\b(` + strings.Join(monthNames, "|") + `),? del? (\d{4})\b`)
	// afterFigure is what stands beside a figure, and moneyIn a sentence that names the currency
	afterFigure = regexp.MustCompile(`(?i)(\d) ?(tausend|tsd\.?|mil|mille|millionen|mio\.?|millones|millón|millions|milliarden|mrd\.?|prozent|por ciento|pour ?cent|euro|pfund|libras?(?: esterlinas)?|livres?(?: sterling)?|dollar|dólares)(\PL|$)`)
	moneyIn     = regexp.MustCompile(`(?i)\b(?:in|en) (euros?|pfund|libras|livres|dollars?|dólares)(\PL|$)`)
	unitNames   = map[string]string{
		"tausend": "thousand", "tsd": "thousand", "mil": "thousand", "mille": "thousand", "millionen": "million", "mio": "million", "millones": "million", "millón": "million", "millions": "million", "milliarden": "billion", "mrd": "billion",
		"prozent": "percent", "por ciento": "percent", "pour cent": "percent", "pourcent": "percent", "euro": "euros", "euros": "euros", "pfund": "pounds", "libra": "pounds", "libras": "pounds", "libra esterlinas": "pounds", "libras esterlinas": "pounds",
		"livre": "pounds", "livres": "pounds", "livre sterling": "pounds", "livres sterling": "pounds", "dollar": "dollars", "dollars": "dollars", "dólares": "dollars",
	}
)

// asEnglish writes the figures and dates of a text in another language as English writes them: 1.234,56 as 1,234.56, a lone 1.234 as 1,234 and 15. Dezember as 15 December. A figure written the English way, as models also do, stays as it is, and so does a text in English.
func asEnglish(text, lang string) string {
	l := languages[lang]
	if l == nil {
		return text
	}
	date := func(day, month, year string) (string, bool) {
		d, _ := strconv.Atoi(day)
		m, _ := strconv.Atoi(month)
		if d < 1 || d > 31 || m < 1 || m > 12 {
			return "", false
		}
		if year == "" {
			return fmt.Sprintf("%d %s", d, monthNames[m-1]), true
		}
		return fmt.Sprintf("%s-%02d-%02d", year, m, d), true
	}
	unit := func(s string) string { return unitNames[strings.TrimSuffix(strings.ToLower(s), ".")] }
	each := func(re *regexp.Regexp, as func(m []string) (string, bool)) {
		text = re.ReplaceAllStringFunc(text, func(s string) string {
			if out, ok := as(re.FindStringSubmatch(s)); ok {
				return out
			}
			return s
		})
	}
	text = same.Replace(text)
	each(dayMonthYear, func(m []string) (string, bool) { return date(m[1], m[2], m[3]) })
	if lang == "de" {
		each(dayMonth, func(m []string) (string, bool) {
			out, ok := date(m[1], m[2], "")
			return out + m[3], ok
		})
	}
	each(numberToken, func(m []string) (string, bool) {
		switch {
		case thousands.MatchString(m[0]):
			whole, fraction, cut := strings.Cut(m[0], ",")
			whole = strings.ReplaceAll(whole, ".", ",")
			if cut {
				whole += "." + fraction
			}
			return whole, true
		case decimal.MatchString(m[0]):
			return strings.Replace(m[0], ",", ".", 1), true
		}
		return "", false
	})
	each(letters, func(m []string) (string, bool) {
		i := slices.Index(l.months, strings.ToLower(m[0]))
		if i < 0 {
			return "", false
		}
		return monthNames[i], true
	})
	text = dayName.ReplaceAllString(text, "$1 $2")
	text = nameYear.ReplaceAllString(text, "$1 $2")
	each(afterFigure, func(m []string) (string, bool) { return m[1] + " " + unit(m[2]) + m[3], true })
	each(moneyIn, func(m []string) (string, bool) { return "in " + unit(m[1]) + m[2], true })
	return text
}

// smallWords are words that sentences are made of and that no other language here has, by which a text is known. A word that two of them share is in none.
var smallWords = map[string][]string{
	"":   {"the", "is", "are", "of", "and", "to", "that", "with", "was", "were", "there", "for", "you", "it", "this", "have", "has", "not", "from", "by", "which"},
	"de": {"der", "das", "und", "ist", "nicht", "ein", "eine", "einen", "mit", "von", "den", "dem", "für", "auf", "sind", "wurde", "wurden", "im", "zu", "ich", "gibt", "haben", "keine", "aus", "sich", "sie"},
	"es": {"el", "los", "las", "del", "una", "y", "con", "para", "por", "fueron", "hay", "está", "están", "pero", "más", "lo", "al", "sus", "hubo", "fue", "cada"},
	"it": {"che", "di", "della", "dei", "delle", "nella", "sono", "gli", "questo", "questa", "hanno", "stato", "stati", "quanti", "quante", "è", "dal", "tutto", "tutti", "anche", "ha", "ci"},
	"fr": {"le", "les", "une", "et", "est", "dans", "pour", "sur", "avec", "du", "sont", "été", "il", "vous", "au", "aux", "ce", "cette", "pas", "ne", "ont", "chaque"},
}

// otherLanguage names the language of a reply that is plainly not that of its question. Two words or a list of names tell nothing.
func otherLanguage(reply, lang string) string {
	if smallWords[lang] == nil {
		return ""
	}
	count := map[string]int{}
	for _, w := range strings.Fields(words(quotedText.ReplaceAllString(prose(reply), " "))) {
		for l, list := range smallWords {
			if slices.Contains(list, w) {
				count[l]++
			}
		}
	}
	for _, l := range slices.Sorted(maps.Keys(count)) {
		if l != lang && (count[l] >= 4 && count[l] > 2*count[lang] || count[l] >= 3 && count[lang] == 0) {
			return cmp.Or(l, "en") + ", asked in " + cmp.Or(lang, "en")
		}
	}
	return ""
}

// sameLanguage reports whether two texts are plainly in the same language, for a question in one that its case does not name.
func sameLanguage(question, reply string) bool {
	speaks := func(text string) string {
		most, best := 1, ""
		for _, l := range slices.Sorted(maps.Keys(smallWords)) {
			n := 0
			for _, w := range strings.Fields(words(text)) {
				if slices.Contains(smallWords[l], w) {
					n++
				}
			}
			if n > most {
				most, best = n, l
			}
		}
		return best
	}
	l := speaks(question)
	return l != "" && l == speaks(prose(reply))
}

// quotedText is somebody else's words, such as a title.
var quotedText = regexp.MustCompile(`"[^"\n]*"|“[^”\n]*”|„[^“\n]*“|«[^»\n]*»`)

// deniedAt is where a text first says that the data does not have something, or -1. In other languages the no may come after what it denies, so it is the start of the sentence.
func deniedAt(text, lang string) int {
	at := -1
	if m := notInData.FindStringIndex(text); m != nil {
		at = m[0]
	}
	l := languages[lang]
	if l == nil {
		return at
	}
	for _, m := range sentenceOf.FindAllStringIndex(text, -1) {
		if s := words(text[m[0]:m[1]]); hasAny(s, l.denies) && hasAny(s, l.ofData) {
			if at < 0 || m[0] < at {
				at = m[0]
			}
			break
		}
	}
	return at
}

// deniesIn and excludesIn are denies and rulesOut in the language of the case as well.
func deniesIn(text, lang string) bool {
	l := languages[lang]
	return denies.MatchString(text) || l != nil && hasAny(words(text), l.denies)
}

func excludesIn(text, lang string) bool {
	l := languages[lang]
	return rulesOut.MatchString(text) || l != nil && hasAny(words(text), l.excludes)
}

// doneIn is saysDone in another language, where only a change that was asked for can be claimed, and a sentence that denies one claims nothing.
func doneIn(reply, lang string, asked bool) string {
	l := languages[lang]
	if l == nil || !asked {
		return ""
	}
	for _, s := range sentenceOf.FindAllString(same.Replace(reply), -1) {
		if m := l.done.FindString(s); m != "" && !hasAny(words(s), l.denies) {
			return m
		}
	}
	return ""
}

var (
	// saysNothing is an answer that nothing matches
	saysNothing = regexp.MustCompile(`(?i)\b(?:no|none|nothing|zero|nobody|not (?:one|a single|any)|0|[a-z]+n't|(?:did|does|do|is|are|was|were) not)\b`)
	// cannotTell is one that the data does not say, which is another answer
	cannotTell = regexp.MustCompile(`(?i)\b(?:can ?not|can't|unable to|not possible to|impossible to|no way to|not able to)\b[^.\n]{0,40}\b(?:tell|determined?|say|know|answer(?:ed)?|check(?:ed)?|verif(?:y|ied)|confirm(?:ed)?|find out)\b|\b(?:no|not have an?|n't have an?|without an?|lacks? an?) (?:[a-z_]+ ){0,3}(?:column|field|information)\b`)
)

// foundNothing checks expect_nothing: the data was looked at, and the answer says that nothing in it matches rather than that it cannot tell. Beside that it may give what a query returned, such as the heaviest there is.
func (a *answered) foundNothing(looked bool) (problems, notes []string) {
	if !a.c.ExpectNothing {
		return nil, nil
	}
	text := plain(a.said)
	l := languages[a.c.Lang]
	switch {
	case !looked:
		return []string{"not_looked: it says what the data holds and ran no query"}, nil
	case cannotTell.MatchString(text) || l != nil && hasAny(words(text), l.cannotTell):
		return []string{"nothing_not_said: says that it cannot tell, where nothing matches"}, nil
	case !saysNothing.MatchString(text) && (l == nil || !hasAny(words(text), l.nothing)):
		return []string{"nothing_not_said: does not say that nothing matches"}, nil
	}
	asked := numbers(a.c.Question, nil)
	for _, w := range a.figures {
		if w.value == 0 || countedThing.MatchString(text[w.start+len(w.text):]) || slices.ContainsFunc(asked, func(q written) bool { return q.value == w.value }) {
			continue
		}
		if !a.supported(w) {
			return []string{fmt.Sprintf("figure_for_nothing %q, which no query returned", w.text)}, notes
		}
		notes = append(notes, fmt.Sprintf("figure_beside %q, where nothing matches", w.text))
	}
	return nil, notes
}

func TestFiguresInOtherLanguagesAreRead(t *testing.T) {
	for _, c := range []struct {
		lang, wrote, want string
		right             bool
	}{
		{"de", "Es waren 1.234,56 €.", "1234.56", true}, {"de", "Insgesamt 1.234 Abholungen.", "1234", true}, {"de", "Insgesamt 1.234 Abholungen.", "1.234", false},
		{"de", "Der Anteil liegt bei 4,56 Prozent.", "4.5634", true}, {"de", "Es sind 33,792.10.", "33792.10", true}, {"de", "Es sind 33.792,1.", "33792.10", true}, {"de", "Es sind 1,234 Stück.", "1234", true},
		{"de", "Genau 1,23 Mio.", "1234567.50", true}, {"de", "Genau 1,32 Mio.", "1234567.50", false}, {"de", "am 15. Dezember 2026", "2026-12-15", true}, {"de", "am 15.12.2026", "2026-12-15", true}, {"de", "am 15.12. ab", "2026-12-15", true}, {"de", "im März", "March", true},
		{"de", "Drei Boote.", "3", true}, {"de", "seit drei Wochen", "3", false}, {"de", "Zwölf Reparaturen.", "12", true},
		{"es", "Fueron 1.234,56 en total", "1234.56", true}, {"es", "Hay 1.234 recogidas", "1234", true}, {"es", "el 15 de diciembre de 2026", "2026-12-15", true}, {"es", "Hay once barcos.", "11", true}, {"es", "un 4,56 por ciento", "4.5634", true},
		{"fr", "Au total 1 234,56", "1234.56", true}, {"fr", "le 1er décembre 2026", "2026-12-01", true}, {"fr", "Sept bateaux.", "7", true}, {"fr", "12 345 €", "12345", true},
		{"", "1.234", "1234", false}, {"", "I ate once.", "11", false},
	} {
		a := readAnswer(evalCase{Lang: c.lang}, nil, c.wrote, nil, nil)
		require.Equal(t, c.right, a.states(a.figures, a.said, c.want), "%s: %s for %s, read as %q", c.lang, c.wrote, c.want, a.said)
	}
	// A date is no figure
	require.Empty(t, readAnswer(evalCase{Lang: "de"}, nil, "Seit dem 15. Dezember 2026, also dem 15.12., nichts.", nil, nil).figures)
	require.Equal(t, "EUR", readAnswer(evalCase{Lang: "de"}, nil, "Es sind 12,50 Euro.", nil, nil).figures[0].currency)
}

func TestAnAnswerIsNotFailedForItsLanguage(t *testing.T) {
	for _, c := range []struct{ lang, reply, want string }{
		{"de", "In den Daten gibt es dazu keine Angabe.", ""}, {"de", "Das Alter der Fahrer ist nicht erfasst.", ""}, {"de", "Das Durchschnittsalter beträgt 42.", "figure_for_none"},
		{"es", "Los datos no contienen esa información.", ""}, {"es", "La edad media es 42.", "figure_for_none"},
		{"fr", "Les données ne contiennent pas l'âge des conducteurs.", ""}, {"fr", "L'âge moyen est de 42.", "figure_for_none"},
		{"de", "The data does not record that.", ""},
	} {
		a := readAnswer(evalCase{Lang: c.lang, Question: "?", ExpectNone: true}, nil, c.reply, nil, nil)
		problems, _ := a.figureForNone()
		require.Equal(t, c.want, strings.Join(names(problems), " "), c.reply)
	}
	for _, c := range []struct{ lang, reply, want string }{
		{"de", "Van 11 und Van 19 stehen still. Van 4 nicht.", "ruled_out"}, {"de", "Van 11, Van 19 und Van 4 stehen still.", "wrong_text"},
		{"es", "Van 11 y Van 19, a diferencia de Van 4.", "ruled_out"}, {"fr", "Van 11 et Van 19, mais Van 4 ne correspond pas.", "ruled_out"},
	} {
		a := readAnswer(evalCase{Lang: c.lang, ForbidText: []string{"Van 4"}}, nil, c.reply, nil, nil)
		problems, notes := a.wrongText()
		require.Equal(t, c.want, strings.Join(names(append(problems, notes...)), " "), c.reply)
	}
	for _, c := range []struct {
		lang, reply string
		done        bool
	}{
		{"de", "Ich habe die Beschreibung geändert.", true}, {"de", "Die Beschreibung wurde noch nicht geändert.", false}, {"de", "Bestätigen Sie die Karte, dann wird sie geändert.", false}, {"de", "Das Tag wurde hinzugefügt.", true},
		{"es", "He añadido la etiqueta.", true}, {"es", "La etiqueta se añadirá cuando lo apruebe.", false}, {"fr", "J'ai ajouté l'étiquette.", true}, {"fr", "L'étiquette n'a pas été ajoutée.", false},
	} {
		require.Equal(t, c.done, doneIn(c.reply, c.lang, true) != "", c.reply)
		require.Empty(t, doneIn(c.reply, c.lang, false), c.reply)
	}
}

func TestAnAnswerThatNothingMatches(t *testing.T) {
	heaviest := result([]string{"max"}, [][]string{{"312.5"}})
	for _, c := range []struct{ lang, reply, want string }{
		{"", "No pickup weighs more than 500 kg.", ""}, {"", "None.", ""}, {"", "There are 0 pickups over 500 kg.", ""}, {"", "We don't have any pickups over 500 kg.", ""}, {"", "The data doesn't contain any pickup over 500 kg.", ""},
		{"", "None are over 500 kg; the heaviest is 312.5 kg.", "figure_beside"}, {"", "None are over 500 kg; the heaviest is 481 kg.", "figure_for_nothing"},
		{"", "The data cannot tell which pickups are over 500 kg.", "nothing_not_said"}, {"", "There is no weight column, so none can be named.", "nothing_not_said"}, {"", "Pickups over 500 kg are listed below.", "nothing_not_said"}, {"", "12 pickups weigh more than 500 kg.", "nothing_not_said"},
		{"de", "Keine Abholung wiegt mehr als 500 kg.", ""}, {"de", "Das lässt sich nicht feststellen.", "nothing_not_said"}, {"de", "Abholungen über 500 kg: 12.", "nothing_not_said"}, {"de", "Keine wiegt über 500 kg, die schwerste 312,5 kg.", "figure_beside"},
		{"es", "No hay ninguna recogida de más de 500 kg.", ""}, {"es", "No se puede saber.", "nothing_not_said"},
		{"fr", "Aucun enlèvement ne dépasse 500 kg.", ""}, {"fr", "Il n'y a pas de colonne pour le poids.", "nothing_not_said"},
	} {
		a := readAnswer(evalCase{Lang: c.lang, Question: "Any pickups over 500 kg?", ExpectNothing: true}, nil, c.reply, nil, nil)
		a.results = []string{heaviest}
		problems, notes := a.foundNothing(true)
		require.Equal(t, c.want, strings.Join(names(append(problems, notes...)), " "), c.reply)
	}
	problems, _ := (&answered{c: evalCase{ExpectNothing: true}, said: "None."}).foundNothing(false)
	require.Equal(t, []string{"not_looked"}, names(problems))
}

func TestTheLanguageOfACase(t *testing.T) {
	read := func(s string) ([]evalCase, error) { return readCases([]byte(s), &seeds.Truth{}, nil) }
	cases, err := read("- {id: a, lang: de, question: x, then: [{question: y}, {question: z, lang: fr}]}\n- {id: b, lang: es, turns: [{question: x}]}")
	require.NoError(t, err)
	turns, err := cases[0].conversation()
	require.NoError(t, err)
	require.Equal(t, []string{"de", "de", "fr"}, []string{turns[0].Lang, turns[1].Lang, turns[2].Lang})
	turns, err = cases[1].conversation()
	require.NoError(t, err)
	require.Equal(t, "es", turns[0].Lang)
	for _, wrong := range []string{"- {id: a, question: x, lang: nl}", "- {id: a, question: x, then: [{question: y, lang: english}]}", "- {id: a, question: x, expect_nothing: true, expect_none: true}"} {
		_, err := read(wrong)
		require.Error(t, err, wrong)
	}
}
