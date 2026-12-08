package googledrive

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

// sheetsServer answers spreadsheets.get as the Sheets API v4 documents: a fields=sheets.properties request returns every sheet's properties, and grid data comes back only for the sheets the requested ranges intersect, where a range with no sheet name addresses the first visible sheet.
func sheetsServer(t *testing.T) *sheets.Service {
	t.Helper()

	q1 := &sheets.SheetProperties{SheetId: 0, Title: "Q1", Index: 0, SheetType: "GRID", GridProperties: &sheets.GridProperties{RowCount: 100}}
	scratch := &sheets.SheetProperties{SheetId: 1, Title: "Scratch's", Index: 1, SheetType: "GRID", Hidden: true, GridProperties: &sheets.GridProperties{RowCount: 10}}
	header := func(values ...string) []*sheets.GridData {
		row := &sheets.RowData{}
		for _, v := range values {
			row.Values = append(row.Values, &sheets.CellData{FormattedValue: v})
		}
		return []*sheets.GridData{{RowData: []*sheets.RowData{row}}}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		var body sheets.Spreadsheet
		switch {
		case query.Get("fields") == "sheets.properties":
			body.Sheets = []*sheets.Sheet{{Properties: q1}, {Properties: scratch}}
		case query.Get("includeGridData") == "true":
			for _, rng := range query["ranges"] {
				switch rng {
				case "1:1", "'Q1'!1:1":
					body.Sheets = append(body.Sheets, &sheets.Sheet{Properties: q1, Data: header("Region", "Revenue")})
				case "'Scratch''s'!1:1":
					body.Sheets = append(body.Sheets, &sheets.Sheet{Properties: scratch, Data: header("Note")})
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&body)
	}))
	t.Cleanup(server.Close)

	service, err := sheets.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	require.NoError(t, err)
	return service
}

// include_worksheets documents one table per sheet, so every sheet, hidden ones included, comes back with its own header row.
func TestSheets_ReadsEverySheetsHeaderRow(t *testing.T) {
	tabs, err := (&sheetsClient{service: sheetsServer(t)}).sheets(t.Context(), "forecast", 1)
	require.NoError(t, err)

	assert.Equal(t, []sheetTab{
		{Title: "Q1", Columns: []string{"Region", "Revenue"}, RowCount: 100},
		{Title: "Scratch's", Columns: []string{"Note"}, RowCount: 10, Hidden: true},
	}, tabs)
}

// A sheet with fewer rows than header_row has no header row to read, and the Sheets API refuses a range past a sheet's grid with 400 "exceeds grid limits", failing the whole request. That sheet is catalogued without columns and the other sheets keep theirs.
func TestSheets_SheetShorterThanTheHeaderRowKeepsTheOthers(t *testing.T) {
	long := &sheets.SheetProperties{SheetId: 0, Title: "Q1", SheetType: "GRID", GridProperties: &sheets.GridProperties{RowCount: 100}}
	short := &sheets.SheetProperties{SheetId: 1, Title: "Notes", SheetType: "GRID", GridProperties: &sheets.GridProperties{RowCount: 1}}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if query.Get("fields") == "sheets.properties" {
			_ = json.NewEncoder(w).Encode(&sheets.Spreadsheet{Sheets: []*sheets.Sheet{{Properties: long}, {Properties: short}}})
			return
		}
		var body sheets.Spreadsheet
		for _, rng := range query["ranges"] {
			switch rng {
			case "'Q1'!3:3":
				body.Sheets = append(body.Sheets, &sheets.Sheet{Properties: long, Data: []*sheets.GridData{{RowData: []*sheets.RowData{{Values: []*sheets.CellData{{FormattedValue: "Region"}}}}}}})
			default:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Range (` + rng + `) exceeds grid limits.","status":"INVALID_ARGUMENT"}}`))
				return
			}
		}
		_ = json.NewEncoder(w).Encode(&body)
	}))
	t.Cleanup(server.Close)
	service, err := sheets.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	require.NoError(t, err)

	tabs, err := (&sheetsClient{service: service}).sheets(t.Context(), "forecast", 3)
	require.NoError(t, err)
	assert.Equal(t, []sheetTab{
		{Title: "Q1", Columns: []string{"Region"}, RowCount: 100},
		{Title: "Notes", RowCount: 1},
	}, tabs)
}
