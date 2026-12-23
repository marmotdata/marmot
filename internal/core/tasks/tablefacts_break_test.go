package tasks

import (
	"context"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

type someMarks []assetdetail.FieldAnnotation

func (m someMarks) ListFieldAnnotations(context.Context, string) ([]assetdetail.FieldAnnotation, error) {
	return m, nil
}

// A description is cut to its length first and looked through for addresses after, and half an address is not known for one.
func TestAnAddressAtTheCutDoesNotReachAnAgent(t *testing.T) {
	words := strings.Repeat("Counts returns as negative. ", 5) + "Ask ann.marsh@examplecompany.com."
	marks := someMarks{{Path: "qty", Description: &words}}
	catalogue := &fakeCatalog{assets: map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}}
	s := &Service{marks: marks, catalog: catalogue, sensitive: sensitivity.NewClassifier(sensitivity.NewLookup(catalogue, marks, nil))}
	const statement = "SELECT qty FROM order_lines"
	res := &dataquery.QueryResult{Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: statement, Columns: []string{"qty"}, MRNs: []string{orderLinesMRN}}
	notes, _ := (&governed{svc: s}).tableNotes(t.Context(), scopedIdentity{visible: map[string]bool{orderLinesMRN: true}}, statement, res, from)
	told := strings.Join(notes, "\n")
	if !strings.Contains(told, "Counts returns") {
		t.Fatalf("the words were meant to be told: %q", told)
	}
	if strings.Contains(told, "@") {
		t.Errorf("part of an address after its @ is told: %q", told)
	}
}
