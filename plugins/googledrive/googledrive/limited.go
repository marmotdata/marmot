package googledrive

import (
	"context"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// withoutLimited returns the files without the folders of limited access and everything in them, and how many it left out. Only the folder says that its access is limited, not what is in it. The folder the pipeline names is not in the listing, so it is always read.
func withoutLimited(files []driveItem, config *Config) ([]driveItem, int) {
	index := make(map[string]driveItem, len(files))
	for _, f := range files {
		index[f.ID] = f
	}
	// Without a limit every folder is listed, so an unlisted parent is the drive itself or a folder this login may not open. In a listing that was cut off it may be one of limited access.
	cut := config.MaxFiles > 0 && len(files) >= config.MaxFiles
	var limited func(f driveItem, below map[string]bool) bool
	limited = func(f driveItem, below map[string]bool) bool {
		if f.Limited {
			return true
		}
		if below[f.ID] {
			return false
		}
		below[f.ID] = true
		return slices.ContainsFunc(f.Parents, func(id string) bool {
			if parent, ok := index[id]; ok {
				return limited(parent, below)
			}
			return cut && id != config.DriveID && id != config.FolderID
		})
	}
	kept := make([]driveItem, 0, len(files))
	for _, f := range files {
		if !limited(f, map[string]bool{}) {
			kept = append(kept, f)
		}
	}
	return kept, len(files) - len(kept)
}

// unread names the spreadsheets whose sheets could not be read, so that Marmot keeps the sheets earlier runs found. A Marmot that cannot keep them is not told.
func (c *collector) unread(ctx context.Context) []pluginsdk.NotRead {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return nil
	}
	slices.Sort(c.unreadSheets)
	var parts []pluginsdk.NotRead
	for _, m := range slices.Compact(c.unreadSheets) {
		parts = append(parts, pluginsdk.NotRead{Under: m, Type: "Table", Reason: "The sheets of some spreadsheets could not be read. The login may lack the right to read them."})
	}
	return parts
}
