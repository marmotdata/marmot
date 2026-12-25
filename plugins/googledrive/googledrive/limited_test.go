package googledrive

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
)

func names(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range result.Assets {
		out = append(out, *a.Name)
	}
	return out
}

func limitedFolder(id, name string, parents ...string) driveItem {
	f := folder(id, name, parents...)
	f.Limited = true
	return f
}

func TestAFolderWithLimitedAccessIsLeftOutWithWhatIsInIt(t *testing.T) {
	sheets := &countingSheets{tabs: map[string][]sheetTab{"pay": {{Title: "Pay"}}}}
	result := discover(t, &fakeDrive{items: []driveItem{
		// A file may be listed before the folders above it.
		file("deep", "deep.pdf", "application/pdf", "inner"),
		folder("inner", "Inner", "board"),
		limitedFolder("board", "Board", "finance"),
		spreadsheetItem("pay", "Pay", "board"),
		folder("finance", "Finance", "root"),
		file("open", "open.pdf", "application/pdf", "finance"),
	}}, sheets, nil)
	assert.ElementsMatch(t, []string{"My Drive", "Finance", "Finance/open.pdf"}, names(result))
	assert.Zero(t, sheets.calls(), "its spreadsheets are not even read")
	assert.Empty(t, result.NotRead, "what is left out isn't unread, or Marmot would keep it")
}

func TestACutOffListingKeepsOnlyWhatItKnowsTheFoldersOf(t *testing.T) {
	items := []driveItem{
		folder("finance", "Finance", "drive-1"),
		file("open", "open.pdf", "application/pdf", "finance"),
		file("unknown", "unknown.pdf", "application/pdf", "not-listed"),
	}
	config := pluginsdk.RawConfig{"drive_id": "drive-1", "max_files": 3}
	assert.ElementsMatch(t, []string{"drive-1", "Finance", "Finance/open.pdf"}, names(discover(t, &fakeDrive{items: items}, nil, config)))
	config["max_files"] = 4
	assert.Contains(t, names(discover(t, &fakeDrive{items: items}, nil, config)), "unknown.pdf")
}

// Marmot would keep the tables of a spreadsheet moved to the limited folder with those of the unread one.
func TestUnreadableSheetsAreNotNamedWhenSomethingWasLeftOut(t *testing.T) {
	items := []driveItem{spreadsheetItem("s1", "Budget"), limitedFolder("board", "Board"), spreadsheetItem("pay", "Pay", "board")}
	source := &Source{drive: &fakeDrive{items: items}, sheets: &fakeSheets{err: errors.New("denied")}}
	result, err := source.Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{})
	require.NoError(t, err)
	assert.Contains(t, names(result), "Budget")
	assert.Empty(t, result.NotRead)
}

func TestUnreadableSheetsAreNamed(t *testing.T) {
	config := pluginsdk.RawConfig{}
	items := []driveItem{spreadsheetItem("s1", "Budget")}
	source := &Source{drive: &fakeDrive{items: items}, sheets: &fakeSheets{err: errors.New("denied")}}
	result, err := source.Discover(pluginsdk.AcceptNotRead(t.Context()), config)
	require.NoError(t, err)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, *findAsset(result, "Spreadsheet", "Budget").MRN, result.NotRead[0].Under)
	assert.Equal(t, "Table", result.NotRead[0].Type)
}

// limitedServer lists what it is given and records the queries.
func limitedServer(t *testing.T, answer func(q string) []*drive.File) (*drive.Service, *[]string) {
	t.Helper()
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/files/root") {
			_ = json.NewEncoder(w).Encode(&drive.File{Id: "0ARoot"})
			return
		}
		assert.Contains(t, r.URL.Query().Get("fields"), "inheritedPermissionsDisabled")
		queries = append(queries, r.URL.Query().Get("q"))
		_ = json.NewEncoder(w).Encode(&drive.FileList{Files: answer(r.URL.Query().Get("q"))})
	}))
	t.Cleanup(server.Close)
	service, err := drive.NewService(t.Context(), option.WithEndpoint(server.URL+"/drive/v3/"), option.WithoutAuthentication())
	require.NoError(t, err)
	return service, &queries
}

func TestTheWalkDoesNotEnterAFolderWithLimitedAccess(t *testing.T) {
	service, queries := limitedServer(t, func(q string) []*drive.File {
		if strings.Contains(q, "'finance'") {
			return []*drive.File{{Id: "board", Name: "Board", MimeType: folderMimeType, Parents: []string{"finance"}, InheritedPermissionsDisabled: true}}
		}
		return []*drive.File{{Id: "secret", Name: "secret.pdf"}}
	})
	source := &Source{drive: &driveClient{service: service}}
	result, err := source.Discover(t.Context(), pluginsdk.RawConfig{"folder_id": "finance", "include_worksheets": false})
	require.NoError(t, err)
	assert.Equal(t, []string{"My Drive"}, names(result))
	assert.Len(t, *queries, 1)
}

func TestACutOffListingOfMyDriveKnowsItsTop(t *testing.T) {
	service, _ := limitedServer(t, func(string) []*drive.File {
		return []*drive.File{
			{Id: "top", Name: "top.pdf", MimeType: "application/pdf", Parents: []string{"0ARoot"}},
			{Id: "lost", Name: "lost.pdf", MimeType: "application/pdf", Parents: []string{"not-listed"}},
			{Id: "more", Name: "more.pdf", MimeType: "application/pdf", Parents: []string{"0ARoot"}},
		}
	})
	source := &Source{drive: &driveClient{service: service}}
	result, err := source.Discover(t.Context(), pluginsdk.RawConfig{"max_files": 2, "include_worksheets": false})
	require.NoError(t, err)
	assert.Equal(t, []string{"My Drive", "top.pdf"}, names(result))
}

func TestAtMaxFilesAnEmptiedFolderIsUnreadUnlessSomethingWasLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		items []driveItem
		want  int
	}{
		"nothing left out": {[]driveItem{folder("finance", "Finance", "drive-1"), folder("hr", "HR", "drive-1"), file("open", "open.pdf", "application/pdf", "finance")}, 3},
		"a limited folder": {[]driveItem{folder("finance", "Finance", "drive-1"), limitedFolder("board", "Board", "finance"), file("open", "open.pdf", "application/pdf", "drive-1")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			source := &Source{drive: &fakeDrive{items: tc.items}}
			result, err := source.Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"drive_id": "drive-1", "max_files": 3})
			require.NoError(t, err)
			assert.Len(t, result.NotRead, tc.want)
			for _, n := range result.NotRead {
				assert.Equal(t, *findAsset(result, "Folder", "HR").MRN, n.Under)
			}
		})
	}
}
