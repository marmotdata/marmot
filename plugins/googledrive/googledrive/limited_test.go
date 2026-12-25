package googledrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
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

// answeringSheets fails for the spreadsheets it has an error for.
type answeringSheets map[string]error

func (a answeringSheets) sheets(_ context.Context, id string, _ int) ([]sheetTab, error) {
	if a[id] != nil {
		return nil, a[id]
	}
	return []sheetTab{{Title: "Q1"}}, nil
}

func TestWhatASpreadsheetThatCannotBeReadDoesToTheRun(t *testing.T) {
	busy, forbidden, gone := &googleapi.Error{Code: 429}, &googleapi.Error{Code: 403}, &googleapi.Error{Code: 404}
	quota := &googleapi.Error{Code: 403, Errors: []googleapi.ErrorItem{{Reason: "rateLimitExceeded"}}}
	for name, tc := range map[string]struct {
		answers       answeringSheets
		limited, fail bool
		unread        int
	}{
		"busy":                               {answeringSheets{"a": busy}, false, false, 1},
		"busy, a folder left out":            {answeringSheets{"a": busy}, true, true, 0},
		"over a quota":                       {answeringSheets{"a": quota}, false, false, 1},
		"no right":                           {answeringSheets{"a": forbidden}, false, false, 0},
		"no right, a folder left out":        {answeringSheets{"a": forbidden}, true, false, 0},
		"not one to read, a folder left out": {answeringSheets{"a": &googleapi.Error{Code: 400}}, true, false, 0},
		"login ran out":                      {answeringSheets{"a": &googleapi.Error{Code: 401}}, false, false, 1},
		"login ran out, a folder left out":   {answeringSheets{"a": &googleapi.Error{Code: 401}}, true, true, 0},
		"down, a folder left out":            {answeringSheets{"a": &googleapi.Error{Code: 500}}, true, true, 0},
		"gone, a folder left out":            {answeringSheets{"a": gone}, true, false, 0},
		"no right to any":                    {answeringSheets{"a": forbidden, "b": forbidden}, false, true, 0},
		"no right to one and the other busy": {answeringSheets{"a": forbidden, "b": busy}, false, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			items := []driveItem{spreadsheetItem("a", "Budget"), spreadsheetItem("b", "Forecast")}
			if tc.limited {
				items = append(items, limitedFolder("board", "Board"))
			}
			result, err := (&Source{drive: &fakeDrive{items: items}, sheets: tc.answers}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{})
			if tc.fail {
				require.Error(t, err)
				if tc.limited {
					assert.Contains(t, err.Error(), "Budget", "somebody has to know which one")
					assert.ErrorIs(t, err, tc.answers["a"], "and why")
				}
				return
			}
			require.NoError(t, err)
			assert.Len(t, result.NotRead, tc.unread)
		})
	}
}

func TestABusySheetsAPIIsAskedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		code, failures, asked int
		ok                    bool
	}{
		"busy for a while": {429, 3, 5, true},
		"down for a while": {503, 1, 3, true},
		"no right":         {403, 1, 1, false},
		"busy all along":   {429, 1000, 1 + len(retryWaits), false},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked++
				if asked <= tc.failures {
					w.WriteHeader(tc.code)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"sheets":[{"properties":{"sheetId":1,"title":"Q1","gridProperties":{"rowCount":9}}}]}`))
			}))
			defer server.Close()
			service, err := sheets.NewService(t.Context(), option.WithEndpoint(server.URL), option.WithoutAuthentication())
			require.NoError(t, err)
			client := &sheetsClient{service: service, sleep: func(context.Context, time.Duration) error { return nil }}
			tabs, err := client.sheets(t.Context(), "forecast", 1)
			if tc.ok {
				require.NoError(t, err)
				assert.Len(t, tabs, 1)
			} else {
				require.Error(t, err)
			}
			assert.Equal(t, tc.asked, asked)
			if name == "busy all along" {
				_, err = client.sheets(t.Context(), "budget", 1)
				require.Error(t, err)
				assert.Equal(t, tc.asked+1, asked, "once one read failed to the end, the next is made a single time")
			}
		})
	}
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

// minuteQuota answers 60 reads a minute, as Google does for one user, and 429 past that. It never answers for the spreadsheet broken.
type minuteQuota struct {
	mu     sync.Mutex
	start  time.Time
	minute int
	used   int
}

func (q *minuteQuota) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(300 * time.Millisecond)
	q.mu.Lock()
	defer q.mu.Unlock()
	if m := int(time.Since(q.start) / time.Minute); m != q.minute {
		q.minute, q.used = m, 0
	}
	code, body := http.StatusOK, `{"sheets":[{"properties":{"sheetId":1,"title":"Q1","gridProperties":{"rowCount":9}}}]}`
	if q.used++; q.used > 60 {
		code, body = http.StatusTooManyRequests, `{}`
	} else if strings.Contains(r.URL.Path, "broken") {
		code, body = http.StatusInternalServerError, `{}`
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// A drive of many spreadsheets takes many minutes of the quota, which isn't an outage, and neither is one spreadsheet that never answers.
func TestADriveOfManySpreadsheetsIsReadWithinTheQuota(t *testing.T) {
	for name, broken := range map[string]int{"all answer": 0, "one never answers": 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service, err := sheets.NewService(t.Context(), option.WithHTTPClient(&http.Client{Transport: &minuteQuota{start: time.Now()}}))
				require.NoError(t, err)
				var items []driveItem
				if broken > 0 {
					items = append(items, spreadsheetItem("broken", "Broken"))
				}
				for i := range 300 {
					items = append(items, spreadsheetItem(fmt.Sprint("s", i), fmt.Sprint("Sheet ", i)))
				}
				source := &Source{drive: &fakeDrive{items: items}, sheets: &sheetsClient{service: service, sleep: sleep}}
				result, err := source.Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{})
				require.NoError(t, err)
				assert.Len(t, result.NotRead, broken)
			})
		})
	}
}
