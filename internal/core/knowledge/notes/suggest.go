package notes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/team"
)

const (
	// declinedFor is how long Marmot does not suggest again what a person turned down.
	declinedFor = 90 * 24 * time.Hour
	maxAbout    = 5
	maxEvidence = 300
)

// Suggestion is a fact Marmot would like to note, in one or two sentences.
type Suggestion struct {
	Statement string
	// Question is what someone would ask to need it. It may be empty, and is left out when the person did not write its words either.
	Question string
	// About is what the fact is about, and is empty for one about the setup as a whole.
	About []About
	// Replaces is the asset ID of the fact this one corrects, which has to be about the same thing.
	Replaces string
}

// About is an asset, by ID or MRN, and the one column of it that is meant or none.
type About struct {
	Asset  string
	Column string
}

// Reason is why a suggestion is refused, for a model to read.
type Reason string

const (
	TooLong         Reason = "too_long"
	NotInTheirWords Reason = "not_in_their_words"
	NamesNothing    Reason = "names_nothing"
	HoldsSecret     Reason = "secret"
	AlreadyKnown    Reason = "already_known"
	DeclinedBefore  Reason = "declined_before"
	ReplacesNothing Reason = "replaces_nothing"
	SwitchedOff     Reason = "switched_off"
	NotAPerson      Reason = "not_a_person"
)

// Refusal is a suggestion that is not made. It never holds what another note says.
type Refusal struct {
	Reason Reason
	text   string
}

func (r *Refusal) Error() string { return string(r.Reason) + ": " + r.text }

func refuse(reason Reason, format string, args ...any) error {
	return &Refusal{Reason: reason, text: fmt.Sprintf(format, args...)}
}

var quotedLine = regexp.MustCompile(`(?m)^[ \t]*>.*$`)

var sentenceEnd = regexp.MustCompile(`[.!?]["')\]]*\s+|[。！？]`)

// Suggest notes a fact for a person to confirm, made of what that person wrote. messages are what they themselves wrote in this conversation, and nothing that anybody else, a tool or Marmot said. Nothing but the person who confirms it reads it until then. An error is a *Refusal when the suggestion is not one to make, which is the usual outcome.
func (s *Service) Suggest(ctx context.Context, who auth.Principal, in Suggestion, messages []string, from knowledge.Origin) (*knowledge.Entry, error) {
	if !s.suggests {
		return nil, refuse(SwitchedOff, "Marmot does not suggest facts here")
	}
	if who == nil || who.Type() != auth.PrincipalTypeUser || !who.HasPermission("assets", "view") {
		return nil, refuse(NotAPerson, "only a person who may read the catalog can be asked about a fact")
	}
	in.Statement, in.Question = strings.TrimSpace(visible(in.Statement)), strings.TrimSpace(visible(in.Question))
	switch {
	case in.Statement == "":
		return nil, refuse(NotInTheirWords, "the statement is empty")
	case utf8.RuneCountInString(in.Statement) > maxTitle:
		return nil, refuse(TooLong, "a fact is at most %d characters", maxTitle)
	case strings.Contains(in.Statement, "\n"), len(sentenceEnd.FindAllString(in.Statement+" ", -1)) > 2:
		return nil, refuse(TooLong, "a fact is one or two sentences on one line")
	}
	if len(secrets(in.Statement)) > 0 || llm.CheckNoSecrets(in.Statement) != nil {
		return nil, refuse(HoldsSecret, "it looks like it holds a credential")
	}

	links, names, err := s.resolve(ctx, in.About)
	if err != nil {
		return nil, err
	}
	targets := make([]string, len(links))
	for i, l := range links {
		targets[i] = l.TargetID
	}
	now := time.Now()
	noted, err := s.entries.Noted(ctx, targets, now.Add(-declinedFor), who.ID())
	if err != nil {
		return nil, err
	}
	var old vocabulary
	if in.Replaces != "" {
		i := slices.IndexFunc(noted, func(n knowledge.Noted) bool { return n.AssetID == in.Replaces && n.State == knowledge.StateCurrent })
		if i < 0 {
			return nil, refuse(ReplacesNothing, "a fact only replaces one in force about the same thing")
		}
		old = vocabularyOf(noted[i].Title)
	}
	// A quoted line is what someone else wrote
	messages = slices.Clone(messages)
	for i, m := range messages {
		messages[i] = quotedLine.ReplaceAllString(m, "")
	}
	own := vocabularyOf(messages...)
	source := sourceOf(in.Statement, messages)
	said := evidence(source)
	words, theirs := notTheirs(in.Statement, own, old, names)
	signs := slices.DeleteFunc(slices.Clone(words), hasLetter)
	words = slices.DeleteFunc(words, func(w string) bool { return !hasLetter(w) })
	switch {
	case len(words) > 0:
		return nil, refuse(NotInTheirWords, "the person did not write %s. Use their own words and language: %q", strings.Join(words, ", "), said)
	case len(signs) > 0:
		return nil, refuse(NotInTheirWords, "it uses the sign %s, which can say something the person did not. Write it as they did: %q", strings.Join(signs, " "), said)
	case theirs == 0:
		return nil, refuse(NotInTheirWords, "nothing of it is what the person wrote")
	}
	if denies(in.Statement, own, old) != denies(source, own, old) {
		return nil, refuse(NotInTheirWords, "it leaves out or adds a no. Keep the person's sentence whole: %q", said)
	}
	same := sameWords(in.Statement)
	for _, n := range noted {
		if sameWords(n.Title) != same {
			continue
		}
		if n.Declined {
			return nil, refuse(DeclinedBefore, "a person said that this is not so, or no longer")
		}
		return nil, refuse(AlreadyKnown, "this is noted already")
	}

	from.SaidBy, from.SaidByName, from.Evidence = who.ID(), who.DisplayName(), said
	from.Statement = in.Statement
	from.WordsKey = wordsKey(who.ID(), targets, same)
	day := now.Format(time.DateOnly)
	fields := map[string]any{"as_of": day, "sources": []any{map[string]any{"label": from.SaidByName + ", " + now.Format("2 January 2006")}}}
	if askedInTheirWords(in.Question, own, old, names) {
		fields["question"] = in.Question
	}
	create := CreateInput{
		Kind: "fact", Title: in.Statement, Content: in.Statement, Status: "in_review", Fields: fields, Links: links, Via: from.Via,
		Owners: &[]Owner{{Type: team.OwnerTypeUser, ID: who.ID()}},
	}
	if in.Replaces != "" {
		create.Supersedes = &in.Replaces
	}
	e, err := s.create(ctx, who, create, &suggested{from: from, confirmBy: now.AddDate(0, 0, s.confirmDays)})
	if errors.Is(err, knowledge.ErrAlreadyWaits) {
		return nil, refuse(AlreadyKnown, "this is noted already")
	}
	return e, err
}

// wordsKey is the same for the same words of a person about the same things.
func wordsKey(personID string, targets []string, words string) string {
	targets = slices.Sorted(slices.Values(targets))
	sum := sha256.Sum256([]byte(strings.Join(append([]string{personID, words}, targets...), "\x00")))
	return hex.EncodeToString(sum[:])
}

// resolve finds what a suggestion is about, and the names it may use for them.
func (s *Service) resolve(ctx context.Context, about []About) (links []knowledge.LinkInput, names []string, err error) {
	if len(about) > maxAbout {
		return nil, nil, refuse(NamesNothing, "a fact is about at most %d things", maxAbout)
	}
	for _, a := range about {
		found, err := s.assets.Get(ctx, a.Asset)
		if errors.Is(err, asset.ErrAssetNotFound) || errors.Is(err, asset.ErrNotFound) {
			found, err = s.assets.GetByMRN(ctx, a.Asset)
		}
		if errors.Is(err, asset.ErrAssetNotFound) || errors.Is(err, asset.ErrNotFound) || err == nil && found == nil {
			return nil, nil, refuse(NamesNothing, "no asset has the id or MRN %q", a.Asset)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("finding what a fact is about: %w", err)
		}
		column := ""
		if a.Column != "" {
			var ok bool
			if column, ok = knowledge.ColumnNamed(found.Schema, a.Column); !ok {
				return nil, nil, refuse(NamesNothing, "%q is not a column of it", a.Column)
			}
		}
		for _, name := range []string{deref(found.Name), column} {
			names = append(names, name, name[strings.LastIndexAny(name, "./")+1:])
		}
		if !slices.ContainsFunc(links, func(l knowledge.LinkInput) bool { return l.TargetID == found.ID }) {
			links = append(links, knowledge.LinkInput{TargetID: found.ID, Field: &column})
		}
	}
	return links, names, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// askedInTheirWords reports whether a question says nothing the person did not write.
func askedInTheirWords(question string, own, old vocabulary, names []string) bool {
	if question == "" || strings.Contains(question, "\n") || utf8.RuneCountInString(question) > maxTitle || len(secrets(question)) > 0 || llm.CheckNoSecrets(question) != nil {
		return false
	}
	words, _ := notTheirs(question, own, old, names)
	return !slices.ContainsFunc(words, func(w string) bool { return !asking[w] })
}

var sentence = regexp.MustCompile(`[^\n.!?。！？]+(?:[.!?。！？]+[^\s.!?。！？][^\n.!?。！？]*)*[.!?。！？]*`)

// sourceOf is the sentence of the person that holds most of a statement. The rest of what they wrote beside it is nobody's business.
func sourceOf(statement string, messages []string) string {
	want := wordsOf(statement)
	best, most := "", 0
	for _, m := range messages {
		for _, part := range sentence.FindAllString(m, -1) {
			has, n := vocabularyOf(part), 0
			for _, w := range want {
				if has[w.key] {
					n++
				}
			}
			if n > 0 && n >= most {
				best, most = part, n
			}
		}
	}
	return strings.Join(strings.Fields(llm.Scrub(best)), " ")
}

// evidence is a sentence as it is kept: cut and without credentials.
func evidence(source string) string {
	best := llm.RedactSecrets(source)
	for _, secret := range secrets(best) {
		best = strings.ReplaceAll(best, secret, "[redacted]")
	}
	if r := []rune(best); len(r) > maxEvidence {
		best = string(r[:maxEvidence-1]) + "…"
	}
	return best
}
