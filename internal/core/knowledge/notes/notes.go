// Package notes makes knowledge entries, which are an asset, a record and a page kept by three services.
package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/team"
)

const (
	maxTitle = 255
	// writeTimeout bounds making an entry, and undoing one that could not be finished, once the caller is no longer waited for.
	writeTimeout = 30 * time.Second
)

// Owner is a person or team that owns an entry.
type Owner struct {
	Type string `json:"type" validate:"required" enums:"user,team"`
	ID   string `json:"id" validate:"required"`
} // @name KnowledgeEntryOwner

// CreateInput is a new entry with its text.
type CreateInput struct {
	Kind string `json:"kind" validate:"required" enums:"policy,decision,runbook,incident,guide,reference,fact,brand-voice,writing-style,design-system" example:"decision"`
	// Title is what people would search for, at most 255 characters. No other entry of the kind may have it.
	Title string `json:"title" validate:"required"`
	// Summary is one sentence saying what the entry is for.
	Summary string `json:"summary,omitempty"`
	// Content is the entry's text in Markdown.
	Content string `json:"content" validate:"required"`
	// Status is one of the kind's statuses. Leave it out for a draft, which someone sets live later.
	Status string `json:"status,omitempty"`
	// Fields are the kind's own fields, such as a decision's decided_at. GET /knowledge/kinds lists them.
	Fields map[string]any `json:"fields,omitempty"`
	// EffectiveFrom and ReviewBy are dates written as YYYY-MM-DD.
	EffectiveFrom *string `json:"effective_from,omitempty"`
	ReviewBy      *string `json:"review_by,omitempty"`
	// Supersedes is the asset ID of the entry of the same kind that this one replaces.
	Supersedes *string `json:"supersedes,omitempty"`
	// Links are the assets the entry is about.
	Links []knowledge.LinkInput `json:"links,omitempty"`
	// Rules link the entry to every asset with a tag, of a type or from a provider.
	Rules []knowledge.RuleInput `json:"rules,omitempty"`
	// Owners are the people and teams who keep it true. Leave it out for the person making it, or send an empty list for none.
	Owners *[]Owner `json:"owners,omitempty"`
	// Via is the way it was asked for, such as mcp, kept with the asset as who wrote it.
	Via string `json:"-"`
} // @name KnowledgeCreateRequest

// suggested is what an entry has that stays out of sight until a person confirms it.
type suggested struct {
	from      knowledge.Origin
	confirmBy time.Time
}

// Service joins the services an entry is kept by.
type Service struct {
	assets  asset.Service
	entries knowledge.Service
	pages   *docs.Service
	teams   *team.Service
	// suggests is off where Marmot may not suggest facts, and confirmDays is how long a suggestion waits for a person.
	suggests    bool
	confirmDays int
	suggesting  sync.Mutex
}

func New(assets asset.Service, entries knowledge.Service, pages *docs.Service, teams *team.Service) *Service {
	return &Service{assets: assets, entries: entries, pages: pages, teams: teams, suggests: true, confirmDays: 14}
}

// WithSuggestions sets whether Marmot may suggest facts, and how many days one waits for a person.
func (s *Service) WithSuggestions(on bool, confirmDays int) *Service {
	s.suggests, s.confirmDays = on, confirmDays
	return s
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", knowledge.ErrInvalid, fmt.Sprintf(format, args...))
}

// Prepare tidies an entry and checks what can be told from it alone: everything but whether the assets and team it names exist. Create does so itself.
func (in *CreateInput) Prepare() (knowledge.Kind, error) {
	k, ok := knowledge.KindByID(in.Kind)
	if !ok {
		return k, invalid("kind must be one of %s", kindIDs())
	}
	in.Title, in.Summary = strings.TrimSpace(in.Title), strings.TrimSpace(in.Summary)
	switch {
	case in.Title == "":
		return k, invalid("a title is required")
	case utf8.RuneCountInString(in.Title) > maxTitle:
		return k, invalid("the title must be at most %d characters", maxTitle)
	case strings.ContainsFunc(in.Title, unicode.IsControl):
		return k, invalid("the title must be one line of text")
	case strings.TrimSpace(in.Content) == "":
		return k, invalid("the entry needs some text")
	case strings.ContainsRune(in.Summary+in.Content, 0):
		return k, invalid("the text holds a character that cannot be stored")
	}
	if in.Status == "" {
		in.Status = k.DraftStatus()
	}
	if in.Owners != nil {
		for _, o := range *in.Owners {
			if o.Type != team.OwnerTypeUser && o.Type != team.OwnerTypeTeam || uuid.Validate(o.ID) != nil {
				return k, invalid("an owner is a user or a team, given by its ID")
			}
		}
	}
	return k, knowledge.CheckInput(k, in.save())
}

func (in *CreateInput) save() knowledge.SaveInput {
	return knowledge.SaveInput{
		Status: in.Status, Fields: in.Fields, EffectiveFrom: in.EffectiveFrom, ReviewBy: in.ReviewBy, Supersedes: in.Supersedes, Links: &in.Links, Rules: &in.Rules,
	}
}

func kindIDs() string {
	ids := make([]string, 0, len(knowledge.Kinds()))
	for _, k := range knowledge.Kinds() {
		ids = append(ids, k.ID)
	}
	return strings.Join(ids, ", ")
}

// MRN is the MRN an entry of a kind with a title has.
func MRN(k knowledge.Kind, title string) string {
	return mrn.Asset(k.Type, knowledge.Provider, title).String()
}

// Create makes an entry with its asset and text, or nothing. An error wraps knowledge.ErrInvalid when the caller can put it right, and is an asset.ExistsError when the kind has an entry of that title.
func (s *Service) Create(ctx context.Context, who auth.Principal, in CreateInput) (*knowledge.Entry, error) {
	return s.create(ctx, who, in, nil)
}

// unconfirmedTitle is the name of the asset of a fact nobody has confirmed.
const unconfirmedTitle = "Suggested fact"

// create makes an entry, or one that is only suggested when sg is set.
func (s *Service) create(ctx context.Context, who auth.Principal, in CreateInput, sg *suggested) (*knowledge.Entry, error) {
	k, err := in.Prepare()
	if err != nil {
		return nil, err
	}
	if err := s.entries.Check(ctx, k.ID, in.save()); err != nil {
		return nil, callers(err)
	}
	var author *string
	if who.Type() == auth.PrincipalTypeUser {
		id := who.ID()
		author = &id
	}
	owners := []Owner{}
	switch {
	case in.Owners != nil:
		owners = *in.Owners
	case author != nil:
		owners = []Owner{{Type: team.OwnerTypeUser, ID: *author}}
	}

	// A caller who hangs up must not leave half an entry
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	id := MRN(k, in.Title)
	title := in.Title
	if sg != nil {
		// Everything that lists, counts or links assets shows a name, so what is suggested stands only in the entry until it is confirmed
		id, title = MRN(k, uuid.NewString()), unconfirmedTitle
	}
	made, err := s.assets.Create(ctx, asset.CreateInput{
		Name: &title, MRN: &id, Type: k.Type, Providers: []string{knowledge.Provider},
		CreatedBy: who.DisplayName(), Writer: in.Via + ":" + string(who.Type()) + ":" + who.ID(), Role: asset.RoleManual, IsStub: sg != nil,
	})
	if err != nil {
		return nil, fmt.Errorf("creating the entry's asset: %w", err)
	}
	entry, err := s.fill(ctx, made, in, sg, owners, who.DisplayName(), author)
	if err != nil {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		defer cancel()
		// Deleting an asset leaves its pages
		if derr := errors.Join(s.clearPages(undo, *made.MRN), s.assets.Delete(undo, made.ID)); derr != nil {
			log.Error().Err(derr).Str("asset_id", made.ID).Msg("A knowledge entry that could not be finished could not be removed")
		}
		return nil, callers(err)
	}
	return entry, nil
}

// fill gives an entry's new asset everything else it is made of. Its record comes last, since saving it may mark another entry superseded.
func (s *Service) fill(ctx context.Context, made *asset.Asset, in CreateInput, sg *suggested, owners []Owner, by string, author *string) (*knowledge.Entry, error) {
	if in.Summary != "" {
		if _, err := s.assets.Update(ctx, made.ID, asset.UpdateInput{UserDescription: &in.Summary, SkipNotification: true}); err != nil {
			return nil, fmt.Errorf("setting the entry's summary: %w", err)
		}
	}
	for _, o := range owners {
		err := s.teams.AddAssetOwner(ctx, made.ID, o.Type, o.ID)
		if errors.Is(err, team.ErrTeamNotFound) {
			return nil, invalid("an owner is a team that does not exist")
		}
		if err != nil {
			return nil, fmt.Errorf("setting the entry's owners: %w", err)
		}
	}
	if sg != nil {
		return s.entries.Suggest(ctx, made.ID, in.save(), sg.from, sg.confirmBy)
	}
	// An entry that had this title and was deleted left its text behind, which would read as part of this one
	if err := s.clearPages(ctx, *made.MRN); err != nil {
		return nil, err
	}
	if _, err := s.pages.CreatePage(ctx, docs.EntityTypeAsset, *made.MRN, docs.CreatePageInput{Title: in.Title, Content: &in.Content}, author); err != nil {
		return nil, fmt.Errorf("saving the entry's text: %w", err)
	}
	entry, err := s.entries.Save(ctx, made.ID, in.save(), by)
	if err != nil {
		// A save that was only not read back is whole, and removing it would leave what it replaced superseded by nothing
		again, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		defer cancel()
		if saved, rerr := s.entries.Get(again, made.ID); rerr == nil && saved.Status != "" {
			return saved, nil
		}
	}
	return entry, err
}

// callers says as knowledge.ErrInvalid what the database refuses about an entry that its caller can put right.
func callers(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "23503":
		return invalid("an owner or an asset it names does not exist")
	case "22P05", "22021":
		return invalid("the entry holds a character that cannot be stored")
	case "54000":
		return invalid("the text is too long to be searched")
	}
	return err
}

func (s *Service) clearPages(ctx context.Context, mrn string) error {
	tree, err := s.pages.GetPageTree(ctx, docs.EntityTypeAsset, mrn)
	if err != nil {
		return fmt.Errorf("reading the entry's pages: %w", err)
	}
	for _, p := range tree.Pages {
		if err := s.pages.DeletePage(ctx, p.ID); err != nil {
			return fmt.Errorf("removing the entry's page: %w", err)
		}
	}
	return nil
}
