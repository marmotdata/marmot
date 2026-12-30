package knowledge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

// ErrStale is returned when a status change names the status the caller saw and the entry has since moved on, so nobody approves something other than what they read.
var ErrStale = errors.New("knowledge entry has changed")

// ErrNeedsPerson is returned when something else than a person decides on what Marmot suggested, or says that a flagged entry still holds.
var ErrNeedsPerson = errors.New("only a person can decide this")

// ErrAlreadyWaits is returned when the same person's same words about the same things wait to be confirmed already.
var ErrAlreadyWaits = errors.New("this waits to be confirmed already")

// ErrUnsaved is returned when marking an entry reviewed that has never been saved, since there is nothing yet to vouch for.
var ErrUnsaved = errors.New("knowledge entry has not been saved")

// SaveInput is everything a person sets on an entry. It replaces what was there, so a field left out is cleared.
type SaveInput struct {
	Status        string         `json:"status"`
	Fields        map[string]any `json:"fields"`
	EffectiveFrom *string        `json:"effective_from,omitempty"`
	ReviewBy      *string        `json:"review_by,omitempty"`
	// Supersedes is the asset ID of the entry this one replaces. It must be the same kind, and is marked superseded once this entry is current.
	Supersedes *string `json:"supersedes,omitempty"`
	// Links and Rules replace the entry's links and rules; leave both out to keep what is there. Only changes are written, so resending thousands of unchanged links is cheap.
	Links *[]LinkInput `json:"links,omitempty"`
	Rules *[]RuleInput `json:"rules,omitempty"`
	// Person is Actor's, for the caller who saves it.
	Person bool `json:"-"`
} // @name KnowledgeSaveInput

// LinkInput links the entry to an asset. Relation defaults to applies_to.
type LinkInput struct {
	Relation string `json:"relation,omitempty"`
	TargetID string `json:"target_id"`
	// Field is the one column of the target the entry is about. Leave it out to keep the one the link names now, or send an empty text for the whole of it.
	Field *string `json:"field,omitempty"`
} // @name KnowledgeLinkInput

// RuleInput links the entry to every asset with a tag, of a type, or from a provider. Relation defaults to applies_to.
type RuleInput struct {
	Relation      string `json:"relation,omitempty"`
	SelectorType  string `json:"selector_type"`
	SelectorValue string `json:"selector_value"`
} // @name KnowledgeRuleInput

// TransitionInput moves an entry to another of its kind's statuses and changes nothing else, the way Publish, Approve, Request changes and Reject do.
type TransitionInput struct {
	To string `json:"to"`
	// From is the status the caller saw. When set and the entry is no longer in it, nothing changes.
	From string `json:"from,omitempty"`
	// Note says why, such as what to change before it is sent again. It is kept with the change.
	Note string `json:"note,omitempty"`
	// Fields fills fields the new status requires that are empty and have no default. Only those fields may be given.
	Fields map[string]any `json:"fields,omitempty"`
	// TimeZone is the caller's IANA time zone, so a date filled in by default is their today. UTC when empty or unknown.
	TimeZone string `json:"time_zone,omitempty"`
} // @name KnowledgeTransitionInput

// Actor is who changes or reads an entry: a name to show and a subject for the audit trail.
type Actor struct {
	ID      string
	Name    string
	Subject string
	// Person is set by a caller that has made sure someone signed in as themselves decides, and not a key, an app or a model that acts for them.
	Person bool
	// MayEdit is set when they may edit knowledge, which it takes to put in force what someone else said.
	MayEdit bool
}

func (a Actor) isPerson(ctx context.Context) bool { return a.Person && !origin.IsAssistant(ctx) }

const maxNote = 1000

const (
	maxLinksPerSave = 5000
	maxRules        = 50
)

type Service interface {
	// Get returns an entry without what is private to the person it was suggested from, and ErrNotFound for one Marmot suggested that nobody has confirmed, so that nothing reads one by mistake.
	Get(ctx context.Context, assetID string) (*Entry, error)
	// GetSuggested is Get for a person, and returns an unconfirmed entry too if they may see it: the one it came from always, and those who may edit knowledge once it was passed on to them. What it returns must not reach a model.
	GetSuggested(ctx context.Context, assetID string, reader Actor) (*Entry, error)
	// Answer is what the person a suggestion came from says to it. Kept, it is in force when they may edit knowledge, and otherwise passed on to those who may. The note says why it is turned down.
	Answer(ctx context.Context, assetID string, keep bool, note string, by Actor) (*Entry, error)
	// Held returns why each of the assets that is an entry held back from models is, for a caller that found them in another way than List and About.
	Held(ctx context.Context, assetIDs []string) (map[string]string, error)
	// Suggest saves a fact, whose asset was made for it as a stub, as one Marmot suggests and nobody has confirmed. in's status must be one that waits.
	Suggest(ctx context.Context, assetID string, in SaveInput, from Origin, confirmBy time.Time) (*Entry, error)
	Save(ctx context.Context, assetID string, in SaveInput, updatedBy string) (*Entry, error)
	Check(ctx context.Context, kindID string, in SaveInput) error
	MarkReviewed(ctx context.Context, assetID string, nextReviewBy *string, by Actor) (*Entry, error)
	// Transition changes the status of an entry. One Marmot suggested is set in force or retired by a person and nobody else, and only by one who may see it.
	Transition(ctx context.Context, assetID string, in TransitionInput, by Actor) (*Entry, error)
	// ExpireUnconfirmed retires what Marmot suggested and nobody confirmed in time, and returns how many that were.
	ExpireUnconfirmed(ctx context.Context, now time.Time) (int, error)
	// Flag has a fact in force looked at again and says why, which holds it back from models until a person says that it still holds. One that is flagged keeps its first reason.
	Flag(ctx context.Context, assetID, reason string) error
	// FlagStale flags the facts about an asset, or about any when assetID is empty, that rest on something that changed: a column they name is gone or has another type, or the asset has another name or left its source.
	FlagStale(ctx context.Context, assetID string) (int, error)
	// AddCheck adds something that has to be so for an entry to hold, and looks at once whether it is. The assistant adds none.
	AddCheck(ctx context.Context, assetID string, in NewCheck, by Actor) (*Check, error)
	// RemoveCheck leaves a line in the entry's history.
	RemoveCheck(ctx context.Context, assetID, checkID string, by Actor) error
	// EvaluateChecks looks at the checks of an entry again, or at all when entryID is empty.
	EvaluateChecks(ctx context.Context, entryID string) error
	// Noted returns the facts that already say something about the assets, or about none, with those a person retired since a day. One nobody confirmed is among them only when it came from saidBy.
	Noted(ctx context.Context, assetIDs []string, declinedSince time.Time, saidBy string) ([]Noted, error)
	List(ctx context.Context, f ListFilter) ([]Summary, int, error)
	Links(ctx context.Context, assetID, relation, cursor string, limit int) (*LinkPage, error)
	About(ctx context.Context, assetID string, f AboutFilter) (*AboutPage, error)
	Counts(ctx context.Context) (*Counts, error)
}

type service struct {
	repo      Repository
	now       func() time.Time
	confirmed func(ctx context.Context, assetID string)
}

// ServiceOption sets something a service can do without.
type ServiceOption func(*service)

// OnConfirmed calls f with the asset of a suggestion once a person has confirmed it, which is when its asset comes into sight.
func OnConfirmed(f func(ctx context.Context, assetID string)) ServiceOption {
	return func(s *service) { s.confirmed = f }
}

func NewService(repo Repository, options ...ServiceOption) Service {
	s := &service{repo: repo, now: time.Now}
	for _, o := range options {
		o(s)
	}
	return s
}

// stateOn is what a status means on a given day: a current entry whose effective date is still ahead is pending.
func stateOn(k Kind, status string, effectiveFrom *string, now time.Time) State {
	st := k.StateOf(status)
	if st == StateCurrent && effectiveFrom != nil && *effectiveFrom > now.Format(dateLayout) {
		return StatePending
	}
	return st
}

func (s *service) kindOf(ctx context.Context, assetID string, unconfirmedToo bool) (Kind, error) {
	t, err := s.repo.AssetType(ctx, assetID, unconfirmedToo)
	if err != nil {
		return Kind{}, err
	}
	k, ok := KindOfType(t)
	if !ok {
		return Kind{}, ErrNotFound
	}
	return k, nil
}

func (s *service) Get(ctx context.Context, assetID string) (*Entry, error) {
	e, err := s.read(ctx, assetID)
	if err != nil {
		return nil, err
	}
	if e.ConfirmBy != nil {
		return nil, ErrNotFound
	}
	e.HidePrivate("")
	return e, nil
}

// HidePrivate takes off an entry what only the person it was suggested from is shown, unless the reader is them.
func (e *Entry) HidePrivate(readerID string) {
	if e.Origin != nil && (readerID == "" || readerID != e.Origin.SaidBy) {
		e.Origin.Evidence, e.Origin.ConversationID, e.Origin.TurnID = "", "", ""
	}
}

func (s *service) GetSuggested(ctx context.Context, assetID string, reader Actor) (*Entry, error) {
	e, err := s.read(ctx, assetID)
	if err != nil {
		return nil, err
	}
	if e.ConfirmBy != nil {
		sees, err := s.repo.MaySee(ctx, assetID, reader)
		if err != nil {
			return nil, err
		}
		if !sees || !reader.isPerson(ctx) {
			return nil, ErrNotFound
		}
	}
	e.HidePrivate(reader.ID)
	return e, nil
}

func (s *service) Held(ctx context.Context, assetIDs []string) (map[string]string, error) {
	return s.repo.Held(ctx, assetIDs)
}

// read returns an entry whether it is confirmed or not, for the service's own use.
func (s *service) read(ctx context.Context, assetID string) (*Entry, error) {
	k, err := s.kindOf(ctx, assetID, true)
	if err != nil {
		return nil, err
	}
	e, err := s.repo.Get(ctx, assetID)
	if err != nil {
		return nil, err
	}
	// The asset's type decides the kind, so an entry whose type was changed reads as its new kind.
	e.Kind = k.ID
	e.State = stateOn(k, e.Status, e.EffectiveFrom, s.now())
	return e, nil
}

func (s *service) Save(ctx context.Context, assetID string, in SaveInput, updatedBy string) (*Entry, error) {
	k, err := s.kindOf(ctx, assetID, false)
	if err != nil {
		return nil, err
	}
	rec, err := s.recordOf(ctx, k, assetID, in)
	if err != nil {
		return nil, err
	}
	rec.updatedBy = updatedBy
	if k.StateOf(rec.status) == StateCurrent && !(Actor{Person: in.Person}).isPerson(ctx) {
		was, err := s.repo.Get(ctx, assetID)
		if err != nil {
			return nil, err
		}
		if was.Origin != nil && k.StateOf(was.Status) != StateCurrent {
			return nil, ErrNeedsPerson
		}
	}
	if err := s.repo.Save(ctx, assetID, *rec); err != nil {
		return nil, err
	}
	return s.Get(ctx, assetID)
}

func (s *service) Suggest(ctx context.Context, assetID string, in SaveInput, from Origin, confirmBy time.Time) (*Entry, error) {
	k, _ := KindByID("fact")
	rec, err := s.recordOf(ctx, k, assetID, in)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(from.Statement) == "" {
		return nil, invalid("a suggestion says something")
	}
	if k.StateOf(rec.status) != StatePending {
		return nil, invalid("a suggestion has to wait for someone to confirm it")
	}
	day := confirmBy.Format(dateLayout)
	rec.origin, rec.confirmBy, rec.updatedBy = &from, &day, from.SaidByName
	if err := s.repo.Save(ctx, assetID, *rec); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "knowledge_entries_words_idx" {
			return nil, ErrAlreadyWaits
		}
		return nil, err
	}
	return s.read(ctx, assetID)
}

// Check says what Save would refuse about an entry of a kind that has no asset yet, so nothing is made for one that cannot be saved.
func (s *service) Check(ctx context.Context, kindID string, in SaveInput) error {
	k, ok := KindByID(kindID)
	if !ok {
		return invalid("unknown kind %q", kindID)
	}
	_, err := s.recordOf(ctx, k, "", in)
	return err
}

// CheckInput is Check for what can be told from the entry alone, without looking up the assets it names.
func CheckInput(k Kind, in SaveInput) error {
	_, err := recordFrom(k, "", in)
	return err
}

// recordFrom is what saving in would write, but for whether the assets it names exist. assetID is empty for an entry that is not made yet.
func recordFrom(k Kind, assetID string, in SaveInput) (*record, error) {
	status, ok := k.status(in.Status)
	if !ok {
		values := make([]string, len(k.Statuses))
		for i, st := range k.Statuses {
			values[i] = st.Value
		}
		return nil, invalid("status must be one of %s", strings.Join(values, ", "))
	}
	fields, err := cleanFields(k, status.Value, in.Fields)
	if err != nil {
		return nil, err
	}
	effectiveFrom, err := cleanDate("In force from", in.EffectiveFrom)
	if err != nil {
		return nil, err
	}
	reviewBy, err := cleanDate("Review by", in.ReviewBy)
	if err != nil {
		return nil, err
	}

	var supersedes *string
	if in.Supersedes != nil && strings.TrimSpace(*in.Supersedes) != "" {
		id := strings.TrimSpace(*in.Supersedes)
		if id == assetID {
			return nil, invalid("an entry cannot replace itself")
		}
		supersedes = &id
	}

	links, err := cleanLinks(assetID, in.Links)
	if err != nil {
		return nil, err
	}
	rules, err := cleanRules(in.Rules)
	if err != nil {
		return nil, err
	}
	return &record{
		kind:          k.ID,
		status:        status.Value,
		fields:        fields,
		effectiveFrom: effectiveFrom,
		reviewBy:      reviewBy,
		supersedes:    supersedes,
		links:         links,
		rules:         rules,
	}, nil
}

// recordOf is recordFrom with the assets it names looked up.
func (s *service) recordOf(ctx context.Context, k Kind, assetID string, in SaveInput) (*record, error) {
	rec, err := recordFrom(k, assetID, in)
	if err != nil {
		return nil, err
	}
	if rec.links != nil && len(*rec.links) > 0 {
		ids := make([]string, 0, len(*rec.links))
		for _, l := range *rec.links {
			ids = append(ids, l.target)
		}
		found, err := s.repo.AssetTypes(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if _, ok := found[id]; !ok {
				return nil, invalid("no asset has the id %q", id)
			}
		}
	}
	if rec.links != nil {
		for i, l := range *rec.links {
			if l.field == nil || *l.field == "" {
				continue
			}
			schema, err := s.repo.Schema(ctx, l.target)
			if err != nil {
				return nil, err
			}
			field, ok := columnNamed(schema, *l.field)
			if !ok {
				return nil, invalid("%q is not a column of the asset it is linked to", *l.field)
			}
			(*rec.links)[i].field = &field
		}
	}
	if rec.supersedes != nil {
		found, err := s.repo.AssetTypes(ctx, []string{*rec.supersedes})
		if err != nil {
			return nil, err
		}
		t, ok := found[*rec.supersedes]
		if !ok {
			return nil, invalid("no asset has the id %q", *rec.supersedes)
		}
		if other, _ := KindOfType(t); other.ID != k.ID {
			return nil, invalid("a %s can only replace another %s", strings.ToLower(k.Label), strings.ToLower(k.Label))
		}
		if stateOn(k, rec.status, rec.effectiveFrom, s.now()) == StateCurrent {
			rec.retire = rec.supersedes
		}
	}
	return rec, nil
}

func (s *service) MarkReviewed(ctx context.Context, assetID string, nextReviewBy *string, by Actor) (*Entry, error) {
	e, err := s.Get(ctx, assetID)
	if err != nil {
		return nil, err
	}
	if e.ReviewReason != "" && !by.isPerson(ctx) {
		return nil, ErrNeedsPerson
	}
	next, err := cleanDate("Next review", nextReviewBy)
	if err != nil {
		return nil, err
	}
	if next != nil && *next <= s.now().Format(dateLayout) {
		return nil, invalid("the next review must be after today")
	}
	if err := s.repo.MarkReviewed(ctx, assetID, next, by.Name, by.isPerson(ctx)); err != nil {
		if errors.Is(err, ErrUnsaved) {
			return nil, invalid("save the entry with a status before marking it reviewed")
		}
		return nil, err
	}
	return s.Get(ctx, assetID)
}

func (s *service) Answer(ctx context.Context, assetID string, keep bool, note string, by Actor) (*Entry, error) {
	if !by.isPerson(ctx) {
		return nil, ErrNeedsPerson
	}
	e, err := s.read(ctx, assetID)
	if err != nil {
		return nil, err
	}
	if e.ConfirmBy == nil || by.ID == "" || e.Origin.SaidBy != by.ID {
		return nil, ErrNotFound
	}
	in := TransitionInput{To: "retired", From: "in_review", Note: note}
	if keep {
		in.To, in.Note = "active", ""
	}
	return s.Transition(ctx, assetID, in, by)
}

func (s *service) Transition(ctx context.Context, assetID string, in TransitionInput, by Actor) (*Entry, error) {
	k, err := s.kindOf(ctx, assetID, true)
	if err != nil {
		return nil, err
	}
	e, err := s.repo.Get(ctx, assetID)
	if err != nil {
		return nil, err
	}
	suggested := e.ConfirmBy != nil
	if suggested {
		// Before anything else is said, since any other answer tells that it is there
		sees, err := s.repo.MaySee(ctx, assetID, by)
		if err != nil {
			return nil, err
		}
		if !sees {
			return nil, ErrNotFound
		}
	}
	to, ok := k.status(in.To)
	if !ok {
		values := make([]string, len(k.Statuses))
		for i, st := range k.Statuses {
			values[i] = st.Value
		}
		return nil, invalid("status must be one of %s", strings.Join(values, ", "))
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > maxNote {
		return nil, invalid("the note must be at most %d characters", maxNote)
	}
	if in.From != "" && in.From != e.Status {
		return nil, ErrStale
	}
	if (suggested || e.Origin != nil && to.State == StateCurrent) && !by.isPerson(ctx) {
		return nil, ErrNeedsPerson
	}
	if suggested && (to.State == StatePending || to.Value == "superseded") {
		return nil, invalid("a suggestion is either kept or turned down")
	}
	if e.Status == to.Value {
		return nil, invalid("it is already %s", strings.ToLower(to.Label))
	}
	if suggested && !by.MayEdit && to.State == StateCurrent {
		if k.StateOf(e.Status) != StatePending {
			return nil, invalid("it was turned down")
		}
		if err := s.repo.PassOn(ctx, assetID); err != nil {
			return nil, err
		}
		return s.read(ctx, assetID)
	}

	fields := make(map[string]any, len(e.Fields)+len(in.Fields))
	for key, v := range e.Fields {
		fields[key] = v
	}
	var defaulted []string
	today := s.now().In(zone(in.TimeZone)).Format(dateLayout)
	for _, f := range k.Fields {
		required := f.Required || slices.Contains(f.RequiredWhen, to.Value)
		given, isGiven := in.Fields[f.Key]
		if isGiven {
			// A status change is not an edit: it may only fill what the new status needs and the entry lacks.
			if v, _ := cleanValue(f, fields[f.Key]); !required || v != nil {
				return nil, invalid("%s can only be changed by editing the %s", f.Label, strings.ToLower(k.Label))
			}
			fields[f.Key] = given
			continue
		}
		if v, _ := cleanValue(f, fields[f.Key]); required && v == nil && f.DefaultToday && f.Type == FieldDate {
			fields[f.Key] = today
			defaulted = append(defaulted, f.Key)
		}
	}
	for key := range in.Fields {
		if !k.hasField(key) {
			return nil, invalid("%s has no field %q", k.Label, key)
		}
	}
	cleaned, err := cleanFields(k, to.Value, fields)
	if err != nil {
		return nil, err
	}

	var supersedes *string
	if e.Supersedes != nil {
		supersedes = &e.Supersedes.ID
	}
	rec := record{
		kind:          k.ID,
		status:        to.Value,
		fields:        cleaned,
		effectiveFrom: e.EffectiveFrom,
		reviewBy:      e.ReviewBy,
		supersedes:    supersedes,
		updatedBy:     by.Name,
		confirmed:     suggested && to.State == StateCurrent,
		event: &statusEvent{
			from:      e.Status,
			to:        to.Value,
			note:      note,
			defaulted: defaulted,
			byName:    by.Name,
			bySubject: by.Subject,
			byPerson:  by.isPerson(ctx),
		},
	}
	if supersedes != nil && stateOn(k, to.Value, e.EffectiveFrom, s.now()) == StateCurrent {
		rec.retire = supersedes
	}
	if err := s.repo.Save(ctx, assetID, rec); err != nil {
		return nil, err
	}
	if rec.confirmed && s.confirmed != nil {
		s.confirmed(ctx, assetID)
	}
	return s.read(ctx, assetID)
}

func (s *service) FlagStale(ctx context.Context, assetID string) (int, error) {
	return s.repo.FlagStale(ctx, assetID, s.now())
}

func (s *service) Flag(ctx context.Context, assetID, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxNote {
		return invalid("say in at most %d characters why it has to be looked at", maxNote)
	}
	return s.repo.Flag(ctx, assetID, reason)
}

func (s *service) Noted(ctx context.Context, assetIDs []string, declinedSince time.Time, saidBy string) ([]Noted, error) {
	return s.repo.Noted(ctx, assetIDs, declinedSince, saidBy)
}

// zone is the named time zone, or UTC for one that is empty or unknown, since a wrong guess at the caller's day is better than refusing the change.
func zone(name string) *time.Location {
	if name = strings.TrimSpace(name); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.UTC
}

func (s *service) List(ctx context.Context, f ListFilter) ([]Summary, int, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	return s.repo.List(ctx, f)
}

func (s *service) Links(ctx context.Context, assetID, relation, cursor string, limit int) (*LinkPage, error) {
	if _, err := s.kindOf(ctx, assetID, false); err != nil {
		return nil, err
	}
	if relation != "" {
		if _, ok := relationByID(relation); !ok {
			return nil, invalid("unknown relation %q", relation)
		}
	}
	return s.repo.Links(ctx, assetID, relation, cursor, clampLimit(limit))
}

// About lists the entries about any asset, knowledge entries included: linked to it, matched to it by a rule, or linked to something that contains it.
func (s *service) About(ctx context.Context, assetID string, f AboutFilter) (*AboutPage, error) {
	if _, err := s.repo.AssetType(ctx, assetID, false); err != nil {
		return nil, err
	}
	for _, k := range f.Kinds {
		if _, ok := KindByID(k); !ok {
			return nil, invalid("unknown kind %q", k)
		}
	}
	for _, src := range f.Sources {
		if src != SourceDirect && src != SourceRule && src != SourceInherited {
			return nil, invalid("source must be direct, rule or inherited")
		}
	}
	if f.Relation != "" {
		if _, ok := relationByID(f.Relation); !ok {
			return nil, invalid("unknown relation %q", f.Relation)
		}
	}
	f.Limit = clampLimit(f.Limit)
	return s.repo.About(ctx, assetID, f)
}

func clampLimit(n int) int {
	if n <= 0 {
		return 25
	}
	if n > 100 {
		return 100
	}
	return n
}

// cleanLinks checks and de-duplicates links. Nil leaves the entry's links as they are.
func cleanLinks(assetID string, in *[]LinkInput) (*[]link, error) {
	if in == nil {
		return nil, nil
	}
	if len(*in) > maxLinksPerSave {
		return nil, invalid("an entry can be saved with at most %d links; use a rule to cover more", maxLinksPerSave)
	}
	seen := map[linkKey]bool{}
	out := make([]link, 0, len(*in))
	for _, l := range *in {
		rel := strings.TrimSpace(l.Relation)
		if rel == "" {
			rel = RelationAppliesTo
		}
		if _, ok := relationByID(rel); !ok {
			return nil, invalid("unknown relation %q", rel)
		}
		id := strings.TrimSpace(l.TargetID)
		if id == "" || id == assetID {
			continue
		}
		key := linkKey{relation: rel, target: id}
		if seen[key] {
			continue
		}
		seen[key] = true
		if l.Field != nil {
			field := strings.TrimSpace(*l.Field)
			if utf8.RuneCountInString(field) > maxText {
				return nil, invalid("a column's name must be at most %d characters", maxText)
			}
			l.Field = &field
		}
		out = append(out, link{linkKey: key, field: l.Field})
	}
	return &out, nil
}

// cleanRules checks rules and stores type and provider values lowercase, as they are matched. Nil leaves the entry's rules as they are.
func cleanRules(in *[]RuleInput) (*[]RuleInput, error) {
	if in == nil {
		return nil, nil
	}
	if len(*in) > maxRules {
		return nil, invalid("an entry can have at most %d rules", maxRules)
	}
	seen := map[RuleInput]bool{}
	out := make([]RuleInput, 0, len(*in))
	for _, r := range *in {
		r.Relation = strings.TrimSpace(r.Relation)
		if r.Relation == "" {
			r.Relation = RelationAppliesTo
		}
		if _, ok := relationByID(r.Relation); !ok {
			return nil, invalid("unknown relation %q", r.Relation)
		}
		r.SelectorValue = strings.TrimSpace(r.SelectorValue)
		switch r.SelectorType {
		case SelectorTag:
		case SelectorType, SelectorProvider:
			r.SelectorValue = strings.ToLower(r.SelectorValue)
		default:
			return nil, invalid("a rule matches by tag, type or provider")
		}
		if r.SelectorValue == "" {
			return nil, invalid("a rule needs a %s to match", r.SelectorType)
		}
		if seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return &out, nil
}

func (s *service) Counts(ctx context.Context) (*Counts, error) {
	return s.repo.Counts(ctx)
}
