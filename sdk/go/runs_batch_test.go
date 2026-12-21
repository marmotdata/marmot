package marmot

import (
	"testing"

	"github.com/go-openapi/strfmt"

	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// A discovery that found only lineage, documentation or glossary terms, or nothing at all, still sends its batch, so the client must not refuse one without assets.
func TestBatchCreateRequest_ValidatesWithoutAssets(t *testing.T) {
	pipeline, source, run := "warehouse", "postgresql", "run-1"
	for name, assets := range map[string][]*models.RunCreateAssetRequest{
		"absent": nil,
		"empty":  {},
	} {
		t.Run(name, func(t *testing.T) {
			req := &models.BatchCreateRequest{
				Assets:       assets,
				PipelineName: &pipeline,
				SourceName:   &source,
				RunID:        &run,
			}
			if err := req.Validate(strfmt.Default); err != nil {
				t.Fatalf("a batch without assets was refused: %v", err)
			}
		})
	}
}
