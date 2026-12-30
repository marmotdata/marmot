package starrocks

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestLinksNotReadNameEveryAssetThatHadThem(t *testing.T) {
	table, view := "mrn://table", "mrn://view"
	assets := []pluginsdk.Asset{{MRN: &table, Type: "Table"}, {MRN: &view, Type: "View"}, {Type: "View"}}
	assert.Equal(t, []pluginsdk.NotRead{{Under: view, Reason: "The views of the database shop could not be read, so the links they give stay as they were."}}, linksNotRead(assets, "View", "views of the database shop"))
	assert.Empty(t, linksNotRead(nil, "View", "views"))
}
