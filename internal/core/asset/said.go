package asset

import (
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// testDay is the key under which a source's fact, such as a unique key or a list of accepted values, holds the day a test last showed it to be so.
const testDay = "tested"

// WithoutTestDays is metadata without the days its facts were last tested, and whether it had any. A list it changes is a copy.
func WithoutTestDays(metadata map[string]interface{}) (map[string]interface{}, bool) {
	var out map[string]interface{}
	for key, value := range metadata {
		facts, ok := value.([]interface{})
		if !ok {
			continue
		}
		var bare []interface{}
		for i, f := range facts {
			fact, _ := f.(map[string]interface{})
			if _, dated := fact[testDay]; !dated {
				continue
			}
			if bare == nil {
				bare = append(bare, facts...)
			}
			without := make(map[string]interface{}, len(fact))
			for k, v := range fact {
				if k != testDay {
					without[k] = v
				}
			}
			bare[i] = without
		}
		if bare == nil {
			continue
		}
		if out == nil {
			out = make(map[string]interface{}, len(metadata))
			for k, v := range metadata {
				out[k] = v
			}
		}
		out[key] = bare
	}
	if out == nil {
		return metadata, false
	}
	return out, true
}

// onlyNewDays reports whether metadata differs in nothing but the days its facts were tested, if at all.
func onlyNewDays(old, now map[string]interface{}) bool {
	a, _ := WithoutTestDays(old)
	b, _ := WithoutTestDays(now)
	return reflect.DeepEqual(a, b)
}

// isNowOfType reports whether an asset is of another type than it says: its MRN names the type its sources give, as after a move, and not the one it has. An asset that another was merged into keeps its own.
func isNowOfType(a *Asset, said string) bool {
	if said == "" || said == a.Type || a.MRN == nil {
		return false
	}
	is, err := mrn.ParseMRN(*a.MRN)
	if err != nil {
		return false
	}
	named := func(t string) bool {
		m, err := mrn.ParseMRN(mrn.New(t, "provider", "name"))
		return err == nil && m.Type == is.Type
	}
	return named(said) && !named(a.Type)
}

// plainWords are the words a source puts around an asset's name when it has no description of it, with the products some name instead of the asset's provider.
var plainWords = wordSet("a the in of for and amqp anypoint firebase firestore google http ibm jms mq mqtt pub solace sns sqs sub timescaledb websocket " + kindWords)

const kindWords = "alias aggregate bucket channel cluster collection continuous data database endpoint exchange external function hypertable index instance materialized project queue realtime service stream subject table topic view"

// place is the end of such a sentence, which names what the asset is in.
var place = regexp.MustCompile(`(?i)\s(?:in|for|of)\s+(?:channel|cluster|collection|database|project)\s+\S+$`)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range words(s) {
		out[w] = true
	}
	return out
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// isMadeUp reports whether a description says nothing the asset's name, type, source and place don't, such as "PostgreSQL table marts.orders in database shop". Many plugins send one when the source has none, and old versions of them will go on to.
func isMadeUp(f ContributionFields) bool {
	known := wordSet(strings.Join(append([]string{f.Type}, f.Providers...), " "))
	if f.Name != nil {
		maps.Copy(known, wordSet(*f.Name))
	}
	isKnown := func(w string) bool { return known[w] || plainWords[w] }
	said := strings.TrimSpace(*f.Description)
	kinds := wordSet(kindWords)
	if !slices.ContainsFunc(words(said), func(w string) bool { return kinds[w] }) {
		return false
	}
	for _, part := range strings.Fields(place.ReplaceAllString(said, "")) {
		if name := strings.LastIndex(part, "."); name >= 0 && len(words(part[name:])) > 0 {
			// What comes before an asset's own name is where it is.
			part = part[name:]
		}
		if slices.ContainsFunc(words(part), func(w string) bool { return !isKnown(w) }) {
			return false
		}
	}
	return true
}

// describes is the description a writer gives, and the one it made up when there is no other.
func describes(role string, f ContributionFields) (said, madeUp *string) {
	switch {
	case f.Description == nil || *f.Description == "":
		return nil, nil
	case role == RoleManual || !isMadeUp(f):
		return f.Description, nil
	}
	if comment := commentIn(f.Metadata); comment != nil {
		// MySQL gives every view the comment "VIEW".
		withComment := f
		withComment.Description = comment
		if !isMadeUp(withComment) {
			return comment, nil
		}
	}
	return nil, f.Description
}

// SaysMore reports whether an asset shows a description made up by a source while a source with these fields has a real one, as on assets last written before the two were told apart.
func SaysMore(a *Asset, role string, f ContributionFields) bool {
	if a == nil || a.Description == nil || *a.Description == "" || !isMadeUp(ContributionFields{Name: a.Name, Type: a.Type, Providers: a.Providers, Description: a.Description}) {
		return false
	}
	said, _ := describes(role, f)
	return said != nil && *said != *a.Description
}

// commentIn is what someone wrote on the asset in the source itself, which some plugins send among the metadata beside a description they made up.
func commentIn(metadata map[string]interface{}) *string {
	for _, key := range []string{"comment", "description"} {
		if said, _ := metadata[key].(string); strings.TrimSpace(said) != "" {
			return &said
		}
	}
	return nil
}
