package googledrive

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
)

// driveServer answers files.list as Drive documents a parents query: "'<id>' in parents" returns only that folder's direct children.
func driveServer(t *testing.T, children map[string][]*drive.File) *drive.Service {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var files []*drive.File
		for id, list := range children {
			if r.URL.Query().Get("q") == "trashed = false and '"+id+"' in parents" {
				files = list
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&drive.FileList{Files: files})
	}))
	t.Cleanup(server.Close)

	service, err := drive.NewService(t.Context(), option.WithEndpoint(server.URL+"/drive/v3/"), option.WithoutAuthentication())
	require.NoError(t, err)
	return service
}

// folder_id is documented as "this folder and everything under it", so files in subfolders are listed too.
func TestDriveList_FolderIDListsEverythingUnderTheFolder(t *testing.T) {
	service := driveServer(t, map[string][]*drive.File{
		"finance": {
			{Id: "reports", Name: "Reports", MimeType: folderMimeType, Parents: []string{"finance"}},
			{Id: "forecast", Name: "Forecast", MimeType: "application/vnd.google-apps.spreadsheet", Parents: []string{"finance"}},
		},
		"reports": {
			{Id: "archive", Name: "Archive", MimeType: folderMimeType, Parents: []string{"reports"}},
			{Id: "budget", Name: "budget.pdf", MimeType: "application/pdf", Parents: []string{"reports"}},
		},
		"archive": {
			{Id: "old", Name: "old.pdf", MimeType: "application/pdf", Parents: []string{"archive"}},
		},
	})

	items, err := (&driveClient{service: service}).list(t.Context(), listOptions{FolderID: "finance", PageSize: 100})
	require.NoError(t, err)

	var ids []string
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	assert.ElementsMatch(t, []string{"reports", "forecast", "archive", "budget", "old"}, ids)
}

// max_files caps the whole walk, not each folder.
func TestDriveList_MaxFilesCapsTheFolderWalk(t *testing.T) {
	service := driveServer(t, map[string][]*drive.File{
		"finance": {
			{Id: "reports", Name: "Reports", MimeType: folderMimeType, Parents: []string{"finance"}},
			{Id: "forecast", Name: "Forecast", MimeType: "application/vnd.google-apps.spreadsheet", Parents: []string{"finance"}},
		},
		"reports": {
			{Id: "budget", Name: "budget.pdf", MimeType: "application/pdf", Parents: []string{"reports"}},
			{Id: "plan", Name: "plan.pdf", MimeType: "application/pdf", Parents: []string{"reports"}},
		},
	})

	items, err := (&driveClient{service: service}).list(t.Context(), listOptions{FolderID: "finance", PageSize: 100, MaxFiles: 3})
	require.NoError(t, err)
	assert.Len(t, items, 3)
}
