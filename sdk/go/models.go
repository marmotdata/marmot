package marmot

import (
	"context"
	"time"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	modelsops "github.com/marmotdata/marmot/sdk/go/internal/gen/client/models"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// ModelConnection is a language model Marmot connects to; its API key is never returned.
type ModelConnection = models.ModelConnection

// ModelConnectionInput is the input for ModelsService.Create and ModelsService.Update.
type ModelConnectionInput = models.ModelConnectionInput

// TestModelRequest is the input for ModelsService.TestInput.
type TestModelRequest = models.TestModelRequest

// ModelProtocol is how Marmot talks to a model: openai or anthropic.
type ModelProtocol = models.ModelProtocol

// ModelTestResult is what a test of a model found; a failed test is a result with OK false, not an error.
type ModelTestResult = models.ModelTestResult

// ModelDefaults are the ids of the models chosen for chat and for agents.
type ModelDefaults = models.ModelDefaults

// ModelDefaultsState is the defaults in force and where they come from.
type ModelDefaultsState = models.ModelDefaultsState

// modelTestTimeout is longer than the two minutes the server gives a model to answer, so the caller gets the server's explanation rather than a timeout of its own.
const modelTestTimeout = 150 * time.Second

// ModelsService manages the language models Marmot connects to and the defaults for chat and agents.
type ModelsService struct {
	gen *apiclient.Marmot
}

// List returns every connected model.
func (s *ModelsService) List(ctx context.Context) ([]*ModelConnection, error) {
	resp, err := s.gen.Models.ListModels(modelsops.NewListModelsParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload.Models, nil
}

// Get fetches a model connection by ID.
func (s *ModelsService) Get(ctx context.Context, id string) (*ModelConnection, error) {
	resp, err := s.gen.Models.GetModel(modelsops.NewGetModelParams().WithContext(ctx).WithID(id), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Create connects a model.
func (s *ModelsService) Create(ctx context.Context, in ModelConnectionInput) (*ModelConnection, error) {
	resp, err := s.gen.Models.CreateModel(modelsops.NewCreateModelParams().WithContext(ctx).WithConnection(&in), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Update replaces a connection's settings; an empty APIKey keeps the stored key unless ClearAPIKey is set.
func (s *ModelsService) Update(ctx context.Context, id string, in ModelConnectionInput) (*ModelConnection, error) {
	resp, err := s.gen.Models.UpdateModel(modelsops.NewUpdateModelParams().WithContext(ctx).WithID(id).WithConnection(&in), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Delete removes a connection. A default that named it then has no model until another is chosen.
func (s *ModelsService) Delete(ctx context.Context, id string) error {
	_, err := s.gen.Models.DeleteModel(modelsops.NewDeleteModelParams().WithContext(ctx).WithID(id), nil)
	return mapErr(err)
}

// Test sends one short message to a connected model.
func (s *ModelsService) Test(ctx context.Context, id string) (*ModelTestResult, error) {
	p := modelsops.NewRunModelTestParamsWithTimeout(modelTestTimeout).WithContext(ctx).WithID(id)
	resp, err := s.gen.Models.RunModelTest(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// TestInput tests settings without saving them; the ID in the request reuses that connection's stored API key.
func (s *ModelsService) TestInput(ctx context.Context, in TestModelRequest) (*ModelTestResult, error) {
	p := modelsops.NewRunModelSettingsTestParamsWithTimeout(modelTestTimeout).WithContext(ctx).WithConnection(&in)
	resp, err := s.gen.Models.RunModelSettingsTest(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Defaults returns the default models.
func (s *ModelsService) Defaults(ctx context.Context) (*ModelDefaultsState, error) {
	resp, err := s.gen.Models.GetModelDefaults(modelsops.NewGetModelDefaultsParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// SetDefaults chooses the default models; an empty ID chooses none, and a default the server's configuration sets must be sent unchanged.
func (s *ModelsService) SetDefaults(ctx context.Context, d ModelDefaults) (*ModelDefaultsState, error) {
	resp, err := s.gen.Models.SetModelDefaults(modelsops.NewSetModelDefaultsParams().WithContext(ctx).WithChoice(&d), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}
