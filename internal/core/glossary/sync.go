package glossary

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/rs/zerolog/log"
)

// synonymsKey holds a term's alternative names. The table has no column
// for them, so they ride along in metadata where search can still reach
// them.
const synonymsKey = "synonyms"

// TermInput is one glossary term as a discovery run found it. Terms are
// keyed by Name, which the source system makes unique and stable, so
// Parent names another term instead of pointing at an ID.
type TermInput struct {
	Name        string                 `json:"name"`
	Definition  string                 `json:"definition"`
	Description string                 `json:"description,omitempty"`
	Parent      string                 `json:"parent,omitempty"`
	Synonyms    []string               `json:"synonyms,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	// RelatedTerms names terms that sit beside this one. Each is linked both ways; a name the glossary does not hold is skipped.
	RelatedTerms []string `json:"related_terms,omitempty"`
}

// SyncResult reports what a sync did. IDsByName lets the caller turn the
// term names an asset carries into the IDs the link table needs.
type SyncResult struct {
	IDsByName map[string]string `json:"-"`
	Created   int               `json:"created"`
	Updated   int               `json:"updated"`
	Unchanged int               `json:"unchanged"`
	// Failed are the terms the sync could not create, such as those past the limit, each with the reason.
	Failed []TermFailure `json:"failed,omitempty"`
}

// TermFailure is a term a sync could not create and why.
type TermFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// SyncTerms upserts the terms a run discovered, keyed by name, and
// resolves their hierarchy in a second pass so the order they arrive in
// does not matter. It is idempotent: running the same input twice leaves
// the same rows behind.
//
// The upsert is unconditional. A run owns definition, description and
// metadata and rewrites them every time; what a person wrote lives in
// user_definition, which nothing here writes and the read path prefers.
//
// Terms whose parent cannot be found stay roots, and a term the sync
// cannot write is reported but does not fail the run: a glossary is
// supporting detail, not a reason to lose an ingestion.
func (s *service) SyncTerms(ctx context.Context, source string, inputs []TermInput) (*SyncResult, error) {
	return s.syncTerms(ctx, source, inputs, false)
}

// ownedTermRefusal is what a run is told about a term it may not write.
const ownedTermRefusal = "a glossary term with this name already exists and was not created by this plugin, so the plugin may not change it"

// SyncOwnedTerms upserts the terms of a source that may only write what it created. The source is recorded on each term it creates, and a term with any other origin is never rewritten, linked or used as a parent.
func (s *service) SyncOwnedTerms(ctx context.Context, source string, inputs []TermInput) (*SyncResult, error) {
	return s.syncTerms(ctx, source, inputs, true)
}

func (s *service) syncTerms(ctx context.Context, source string, inputs []TermInput, owned bool) (*SyncResult, error) {
	if strings.TrimSpace(source) == "" {
		return nil, fmt.Errorf("%w: source is required", ErrInvalidInput)
	}

	result := &SyncResult{IDsByName: make(map[string]string, len(inputs))}

	// First pass: make sure every term in the batch exists. Nothing here
	// touches parent_term_id, so a child may name a parent that appears
	// later in the batch.
	managed := make(map[string]bool, len(inputs))
	for _, in := range inputs {
		name := strings.TrimSpace(in.Name)
		if name == "" {
			continue
		}
		if _, seen := result.IDsByName[name]; seen {
			continue
		}
		// The database leaves an empty tag out, so with one the term would look changed in every run
		in.Tags = slices.DeleteFunc(slices.Clone(in.Tags), func(tag string) bool { return tag == "" })

		existing, err := s.repo.GetByName(ctx, name)
		switch {
		case errors.Is(err, ErrNotFound):
			term := &GlossaryTerm{
				Name:        name,
				Definition:  definitionOf(in),
				Description: descriptionOf(in),
				Metadata:    metadataOf(in),
				Tags:        in.Tags,
				CreatedAt:   time.Now().UTC(),
				UpdatedAt:   time.Now().UTC(),
			}
			if owned {
				term.Source = source
			}
			// Checked per term, as a batch of assets is, so a run creates terms up to the cap and reports the rest.
			if err := s.guard.CheckCreate(ctx, limits.ResourceGlossaryTerms); err != nil {
				logTermFailure(err, source, name, "Could not check the glossary term limit")
				result.Failed = append(result.Failed, TermFailure{Name: name, Error: failureMessage(err)})
				continue
			}
			if err := s.repo.Create(ctx, term, nil); err != nil {
				logTermFailure(err, source, name, "Failed to create glossary term")
				result.Failed = append(result.Failed, TermFailure{Name: name, Error: failureMessage(err)})
				continue
			}
			result.IDsByName[name] = term.ID
			managed[name] = true
			result.Created++

			if s.searchObserver != nil {
				s.searchObserver.OnEntityChanged(ctx, "glossary", term.ID)
			}

		case err != nil:
			return nil, fmt.Errorf("looking up glossary term %q: %w", name, err)

		case owned && existing.Source != source:
			log.Warn().Str("source", source).Str("term", name).Msg("Refused to rewrite a glossary term the source did not create")
			result.Failed = append(result.Failed, TermFailure{Name: name, Error: ownedTermRefusal})

		default:
			result.IDsByName[name] = existing.ID
			managed[name] = true

			updated := *existing
			updated.Definition = definitionOf(in)
			updated.Description = descriptionOf(in)
			updated.Metadata = metadataOf(in)
			updated.Tags = in.Tags

			if sameTerm(existing, &updated) {
				result.Unchanged++
				continue
			}

			updated.UpdatedAt = time.Now().UTC()
			if err := s.repo.Update(ctx, &updated, nil); err != nil {
				log.Error().Err(err).Str("source", source).Str("term", name).
					Msg("Failed to update glossary term")
				continue
			}
			result.Updated++

			if s.searchObserver != nil {
				s.searchObserver.OnEntityChanged(ctx, "glossary", existing.ID)
			}
		}
	}

	// Second pass: hierarchy, now that every name in the batch resolves
	// to an ID.
	for name, parentName := range parentAssignments(inputs) {
		if !managed[name] {
			continue
		}
		termID, ok := result.IDsByName[name]
		if !ok {
			continue
		}

		parentID, ok := result.IDsByName[parentName]
		if !ok {
			// The parent may already be in the catalog from an earlier
			// run, or may not exist at all.
			parent, err := s.repo.GetByName(ctx, parentName)
			if err != nil {
				log.Warn().Str("term", name).Str("parent", parentName).
					Msg("Parent glossary term not found, keeping term as a root")
				continue
			}
			if owned && parent.Source != source {
				log.Warn().Str("source", source).Str("term", name).Str("parent", parentName).
					Msg("Parent glossary term belongs to another source, keeping term as a root")
				continue
			}
			parentID = parent.ID
			result.IDsByName[parentName] = parent.ID
		}

		if parentID == termID {
			continue
		}

		if err := s.repo.SetParent(ctx, termID, &parentID); err != nil {
			log.Error().Err(err).Str("term", name).Str("parent", parentName).
				Msg("Failed to set glossary term parent")
		}
	}

	// Third pass: related terms. Links are only added, as asset links are, so a link a person made stays.
	for _, in := range inputs {
		name := strings.TrimSpace(in.Name)
		termID, ok := result.IDsByName[name]
		if !ok || !managed[name] || len(in.RelatedTerms) == 0 {
			continue
		}
		for _, related := range in.RelatedTerms {
			related = strings.TrimSpace(related)
			relatedID, ok := result.IDsByName[related]
			if !ok {
				other, err := s.repo.GetByName(ctx, related)
				if err != nil || (owned && other.Source != source) {
					log.Debug().Str("term", name).Str("related", related).Msg("Related glossary term not found, skipping the link")
					continue
				}
				relatedID = other.ID
			}
			if relatedID == termID {
				continue
			}
			if err := s.repo.AddRelatedTerm(ctx, termID, relatedID); err != nil {
				log.Error().Err(err).Str("term", name).Str("related", related).Msg("Failed to link related glossary terms")
			}
		}
	}

	return result, nil
}

// logTermFailure logs a term a sync could not create: a limit refusal at warn, anything else at error with msg.
func logTermFailure(err error, source, name, msg string) {
	if _, ok := limits.AsLimitExceeded(err); ok {
		log.Warn().Err(err).Str("source", source).Str("term", name).Msg("Glossary term refused by the limit")
		return
	}
	log.Error().Err(err).Str("source", source).Str("term", name).Msg(msg)
}

// failureMessage is what a run reports for a term it could not create: the limit message for a refused create, also when storage reports one through a registered mapper, and a generic one otherwise so storage detail stays in the logs.
func failureMessage(err error) string {
	if le, ok := limits.AsLimitExceeded(err); ok {
		return le.Error()
	}
	return "failed to create glossary term"
}

// parentAssignments returns the parent name each term should end up
// under. Assignments that would make a term its own ancestor are dropped
// rather than written, so a malformed batch cannot produce a hierarchy
// the UI can never finish walking.
func parentAssignments(inputs []TermInput) map[string]string {
	parents := make(map[string]string, len(inputs))
	for _, in := range inputs {
		name := strings.TrimSpace(in.Name)
		parent := strings.TrimSpace(in.Parent)
		if name == "" || parent == "" || name == parent {
			continue
		}
		parents[name] = parent
	}

	// Every term whose chain of parents loops is dropped, not just the
	// one edge that closes the loop, so which term loses its place does
	// not come down to map order.
	looping := make(map[string]bool)
	for name := range parents {
		seen := map[string]bool{name: true}
		for at := parents[name]; at != ""; at = parents[at] {
			if seen[at] {
				looping[name] = true
				break
			}
			seen[at] = true
		}
	}
	for name := range looping {
		delete(parents, name)
	}

	return parents
}

// definitionOf falls back to the term's own name. The column is NOT NULL
// and a source system will happily hand over a term with no wording yet.
func definitionOf(in TermInput) string {
	if definition := strings.TrimSpace(in.Definition); definition != "" {
		return definition
	}
	return strings.TrimSpace(in.Name)
}

func descriptionOf(in TermInput) *string {
	description := strings.TrimSpace(in.Description)
	if description == "" {
		return nil
	}
	return &description
}

// metadataOf carries the source's own metadata through, with synonyms
// folded in because the table has no column for them.
func metadataOf(in TermInput) map[string]interface{} {
	capHint := len(in.Metadata)
	if capHint < math.MaxInt {
		capHint++
	}

	metadata := make(map[string]interface{}, capHint)
	maps.Copy(metadata, in.Metadata)

	if len(in.Synonyms) > 0 {
		synonyms := make([]interface{}, 0, len(in.Synonyms))
		for _, synonym := range in.Synonyms {
			synonyms = append(synonyms, synonym)
		}
		metadata[synonymsKey] = synonyms
	}

	return metadata
}

// sameTerm reports whether a sync would leave the row exactly as it is,
// so an unchanged term costs no write and no search reindex.
func sameTerm(existing, updated *GlossaryTerm) bool {
	if existing.Definition != updated.Definition {
		return false
	}
	if !samePointer(existing.Description, updated.Description) {
		return false
	}
	if !slices.Equal(existing.Tags, updated.Tags) {
		return false
	}
	return reflect.DeepEqual(existing.Metadata, updated.Metadata)
}

func samePointer(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
