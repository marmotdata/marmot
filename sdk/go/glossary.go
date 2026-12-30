package marmot

import (
	"context"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/glossary"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// GlossaryTerm is a single business-glossary term.
type GlossaryTerm = models.GlossaryTerm

// GlossaryTermList is a paginated set of glossary terms.
type GlossaryTermList = models.GlossaryListResult

// GlossaryListOptions paginates GlossaryService.List.
type GlossaryListOptions struct {
	Limit  int64
	Offset int64
}

// GlossarySearchOptions filters GlossaryService.Search.
type GlossarySearchOptions struct {
	Query        string
	ParentTermID string
	Limit        int64
	Offset       int64
}

// CreateTermInput is the input for GlossaryService.Create.
type CreateTermInput struct {
	Name         string
	Definition   string
	Description  string
	ParentTermID string
	Owners       []TermOwner
	Metadata     map[string]any
}

// UpdateTermInput is the input for GlossaryService.Update. Empty fields are left as they are; GlossaryService.Patch can clear the optional ones.
type UpdateTermInput struct {
	Name         string
	Definition   string
	Description  string
	ParentTermID string
	Owners       []TermOwner
	Metadata     map[string]any
}

// TermPatch is the input for GlossaryService.Patch. A nil field is left as it is; anything else is written, empty values included: new("") clears a text and an empty slice or map clears a list. The server refuses an empty Name, Definition or Owners.
type TermPatch = models.UpdateTermRequest

// TermOwnerPatch is an owner in TermPatch, whose Owners replaces every owner.
type TermOwnerPatch = models.OwnerRequest

// TermOwner references a user or team that owns a glossary term.
type TermOwner struct {
	ID   string
	Type string
}

func ownerRequests(owners []TermOwner) []*models.OwnerRequest {
	if len(owners) == 0 {
		return nil
	}
	out := make([]*models.OwnerRequest, len(owners))
	for i, o := range owners {
		id, typ := o.ID, o.Type
		out[i] = &models.OwnerRequest{ID: &id, Type: &typ}
	}
	return out
}

// GlossaryService manages glossary terms.
type GlossaryService struct {
	gen *apiclient.Marmot
}

// List returns paginated glossary terms.
func (s *GlossaryService) List(ctx context.Context, opts GlossaryListOptions) (*GlossaryTermList, error) {
	p := glossary.NewGetGlossaryListParams().WithContext(ctx)
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	resp, err := s.gen.Glossary.GetGlossaryList(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Search returns glossary terms matching opts.
func (s *GlossaryService) Search(ctx context.Context, opts GlossarySearchOptions) (*GlossaryTermList, error) {
	p := glossary.NewGetGlossarySearchParams().WithContext(ctx)
	if opts.Query != "" {
		p = p.WithQ(&opts.Query)
	}
	if opts.ParentTermID != "" {
		p = p.WithParentTermID(&opts.ParentTermID)
	}
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	resp, err := s.gen.Glossary.GetGlossarySearch(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Get fetches a glossary term by ID.
func (s *GlossaryService) Get(ctx context.Context, id string) (*GlossaryTerm, error) {
	p := glossary.NewGetGlossaryIDParams().WithContext(ctx).WithID(id)
	resp, err := s.gen.Glossary.GetGlossaryID(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Create creates a new glossary term.
func (s *GlossaryService) Create(ctx context.Context, in CreateTermInput) (*GlossaryTerm, error) {
	body := &models.CreateTermRequest{
		Name:         &in.Name,
		Definition:   &in.Definition,
		Description:  in.Description,
		ParentTermID: in.ParentTermID,
		Owners:       ownerRequests(in.Owners),
	}
	if len(in.Metadata) > 0 {
		body.Metadata = in.Metadata
	}
	p := glossary.NewPostGlossaryParams().WithContext(ctx).WithTerm(body)
	resp, err := s.gen.Glossary.PostGlossary(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Update modifies an existing glossary term. Empty fields on in are skipped; use Patch to clear one.
func (s *GlossaryService) Update(ctx context.Context, id string, in UpdateTermInput) (*GlossaryTerm, error) {
	patch := TermPatch{
		Name:         unlessEmpty(in.Name),
		Definition:   unlessEmpty(in.Definition),
		Description:  unlessEmpty(in.Description),
		ParentTermID: unlessEmpty(in.ParentTermID),
		Owners:       ownerRequests(in.Owners),
	}
	if len(in.Metadata) > 0 {
		patch.Metadata = in.Metadata
	}
	return s.Patch(ctx, id, patch)
}

// Patch changes the fields of a glossary term that in sets, and can clear them.
func (s *GlossaryService) Patch(ctx context.Context, id string, in TermPatch) (*GlossaryTerm, error) {
	p := glossary.NewPutGlossaryIDParams().WithContext(ctx).WithID(id).WithTerm(&in)
	resp, err := s.gen.Glossary.PutGlossaryID(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Delete removes a glossary term.
func (s *GlossaryService) Delete(ctx context.Context, id string) error {
	p := glossary.NewDeleteGlossaryIDParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Glossary.DeleteGlossaryID(p, nil)
	return mapErr(err)
}
