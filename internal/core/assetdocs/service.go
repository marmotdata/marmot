package assetdocs

import (
	"context"
	"fmt"
	"time"

	validator "github.com/go-playground/validator/v10"
)

type CreateDocumentationInput struct {
	MRN     string `json:"mrn" validate:"required"`
	Content string `json:"content" validate:"required"`
	Source  string `json:"source" validate:"required"`
}

type GlobalDocumentation struct {
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Documentation struct {
	ID         string    `json:"id"`
	MRN        string    `json:"mrn"`
	Content    string    `json:"content"`
	Source     string    `json:"source"`
	GlobalDocs []string  `json:"global_docs,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// MarkedOpen says that the run that last wrote or confirmed the document marked it as open: see OpenStatistic.
	MarkedOpen bool `json:"-"`
	// ReadAt is when a run last found the document at its source, changed or not. It is zero for one that somebody wrote through the API.
	ReadAt time.Time `json:"-"`
} // @name Documentation

type Service interface {
	Get(ctx context.Context, mrn string) ([]Documentation, error)
	Create(ctx context.Context, doc Documentation) error
	CreateGlobal(ctx context.Context, doc GlobalDocumentation) error
	CombineDocumentation(ctx context.Context, docs []Documentation) ([]Documentation, error)
	// Upsert stores an asset's document from one source, replacing the one it had. open says that the run marked it so: see OpenStatistic.
	Upsert(ctx context.Context, mrn, source, content string, open bool) error
	// Confirm stores an asset's document from one source when it has none from that source yet. One that is there is opened only if it says the same, and closed whatever it says.
	Confirm(ctx context.Context, mrn, source, content string, open bool) error
	// Close closes an asset's document from one source until a run marks it as open again.
	Close(ctx context.Context, mrn, source string) error
	// Delete deletes an asset's document from one source and reports whether there was one.
	Delete(ctx context.Context, mrn, source string) (bool, error)
}

type service struct {
	repo      Repository
	validator *validator.Validate
}

type ServiceOption func(*service)

func NewService(repo Repository, opts ...ServiceOption) Service {
	s := &service{
		repo:      repo,
		validator: validator.New(),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

func (s *service) Get(ctx context.Context, mrn string) ([]Documentation, error) {
	docs, err := s.repo.GetDocumentation(ctx, mrn)
	if err != nil {
		return nil, err
	}

	return s.CombineDocumentation(ctx, docs)
}

func (s *service) Create(ctx context.Context, doc Documentation) error {
	return s.repo.CreateDocumentation(ctx, doc)
}

func (s *service) Upsert(ctx context.Context, mrn, source, content string, open bool) error {
	return s.repo.CreateDocumentation(ctx, Documentation{MRN: mrn, Source: source, Content: content, MarkedOpen: open})
}

func (s *service) Confirm(ctx context.Context, mrn, source, content string, open bool) error {
	return s.repo.ConfirmDocumentation(ctx, mrn, source, content, open)
}

func (s *service) Close(ctx context.Context, mrn, source string) error {
	return s.repo.CloseDocumentation(ctx, mrn, source)
}

func (s *service) Delete(ctx context.Context, mrn, source string) (bool, error) {
	return s.repo.DeleteDocumentation(ctx, mrn, source)
}

func (s *service) CreateGlobal(ctx context.Context, doc GlobalDocumentation) error {
	return s.repo.CreateGlobalDocumentation(ctx, doc)
}

func (s *service) CombineDocumentation(ctx context.Context, docs []Documentation) ([]Documentation, error) {
	if len(docs) == 0 {
		return docs, nil
	}

	// Get all referenced global docs
	globalDocs := make(map[string]string)
	for _, doc := range docs {
		for _, globalSource := range doc.GlobalDocs {
			if _, exists := globalDocs[globalSource]; !exists {
				content, err := s.repo.GetGlobalDocumentation(ctx, globalSource)
				if err != nil {
					return nil, fmt.Errorf("fetching global doc %s: %w", globalSource, err)
				}
				globalDocs[globalSource] = content
			}
		}
	}

	// Create combined docs
	result := []Documentation{}
	for _, doc := range docs {
		combined := doc
		if len(doc.GlobalDocs) > 0 {
			var fullContent string
			fullContent = doc.Content
			for _, globalSource := range doc.GlobalDocs {
				if content, exists := globalDocs[globalSource]; exists {
					fullContent += "\n\n" + content
				}
			}
			combined.Content = fullContent
		}
		result = append(result, combined)
	}

	return result, nil
}
