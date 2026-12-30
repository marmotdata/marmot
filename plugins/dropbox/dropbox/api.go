package dropbox

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
)

// The types below decode only the fields the plugin uses. Dropbox answers with more, such as the account ID of whoever last changed a file, member email addresses and account IDs, and those are never decoded, so they cannot reach the catalog.

// tagged is a Dropbox union value, of which only the tag is read.
type tagged struct {
	Tag string `json:".tag"`
}

type sharingInfo struct {
	ReadOnly             bool   `json:"read_only"`
	SharedFolderID       string `json:"shared_folder_id"`
	ParentSharedFolderID string `json:"parent_shared_folder_id"`
	// NoAccess and TraverseOnly are set on a folder the account may not open, or only pass through to something further down.
	NoAccess     bool `json:"no_access"`
	TraverseOnly bool `json:"traverse_only"`
}

type exportInfo struct {
	ExportAs      string   `json:"export_as"`
	ExportOptions []string `json:"export_options"`
}

// entry is a file, folder or deleted entry from a listing or a read.
type entry struct {
	Tag            string       `json:".tag"`
	Name           string       `json:"name"`
	ID             string       `json:"id"`
	PathLower      string       `json:"path_lower"`
	PathDisplay    string       `json:"path_display"`
	ServerModified string       `json:"server_modified"`
	Rev            string       `json:"rev"`
	Size           int64        `json:"size"`
	ContentHash    string       `json:"content_hash"`
	IsDownloadable *bool        `json:"is_downloadable"`
	ExportInfo     *exportInfo  `json:"export_info"`
	SharingInfo    *sharingInfo `json:"sharing_info"`
}

// extension is the file's lower-case extension without the dot, or "".
func (e *entry) extension() string {
	ext := path.Ext(e.Name)
	if len(ext) < 2 {
		return ""
	}
	return strings.ToLower(ext[1:])
}

func (e *entry) downloadable() bool {
	return e.IsDownloadable == nil || *e.IsDownloadable
}

// exportFormat is the text format a file that cannot be downloaded is exported as, Markdown when Dropbox offers it, or "".
func (e *entry) exportFormat() string {
	if e.ExportInfo == nil {
		return ""
	}
	for _, f := range []string{"markdown", "plain_text"} {
		if e.ExportInfo.ExportAs == f || slices.Contains(e.ExportInfo.ExportOptions, f) {
			return f
		}
	}
	return ""
}

// sharedFolderID is the ID of the shared folder this folder is the mount point of, or "".
func (e *entry) sharedFolderID() string {
	if e.SharingInfo == nil || !namespacePattern.MatchString(e.SharingInfo.SharedFolderID) {
		return ""
	}
	return e.SharingInfo.SharedFolderID
}

// closed reports whether the account itself may not see all of the folder, so fewer people do than see the one it is in.
func (e *entry) closed() bool {
	return e.SharingInfo != nil && (e.SharingInfo.NoAccess || e.SharingInfo.TraverseOnly)
}

// sharedFolder is a shared or team folder the account belongs to.
type sharedFolder struct {
	Name              string   `json:"name"`
	SharedFolderID    string   `json:"shared_folder_id"`
	FolderID          string   `json:"folder_id"`
	PathLower         string   `json:"path_lower"`
	PathDisplay       string   `json:"path_display"`
	IsTeamFolder      bool     `json:"is_team_folder"`
	OwnerDisplayNames []string `json:"owner_display_names"`
	// AccessInheritance says whether the folder has the members of the one it is in. Dropbox leaves out inherit, the default.
	AccessInheritance *tagged `json:"access_inheritance"`
	// ParentSharedFolderID is the shared folder this one is in, if any.
	ParentSharedFolderID string `json:"parent_shared_folder_id"`
}

// restricted reports whether fewer people may see the folder than the one it is in.
func (f *sharedFolder) restricted() bool {
	return f.AccessInheritance != nil && f.AccessInheritance.Tag != "inherit"
}

// sharedLink is a shared link: only its URL, what it points at and who may open it are read.
type sharedLink struct {
	Tag             string `json:".tag"`
	URL             string `json:"url"`
	ID              string `json:"id"`
	PathLower       string `json:"path_lower"`
	LinkPermissions struct {
		ResolvedVisibility *tagged `json:"resolved_visibility"`
		EffectiveAudience  *tagged `json:"effective_audience"`
	} `json:"link_permissions"`
}

// public reports whether anyone with the link may open it, without a password or signing in.
func (l *sharedLink) public() bool {
	if v := l.LinkPermissions.ResolvedVisibility; v != nil {
		return v.Tag == "public"
	}
	if a := l.LinkPermissions.EffectiveAudience; a != nil {
		return a.Tag == "public"
	}
	return false
}

// listFolder lists everything under a folder, recursively, to the end of the listing. It fails rather than return part of a listing.
func listFolder(ctx context.Context, c *client, folder string, maxEntries int) ([]entry, error) {
	var out struct {
		Entries []entry `json:"entries"`
		Cursor  string  `json:"cursor"`
		HasMore bool    `json:"has_more"`
	}
	arg := map[string]any{"path": folder, "recursive": true, "include_deleted": false, "include_mounted_folders": true, "include_non_downloadable_files": true, "limit": 2000}
	if err := c.rpc(ctx, "files/list_folder", arg, &out); err != nil {
		return nil, err
	}
	all := out.Entries
	for page := 1; out.HasMore; page++ {
		if page >= maxPages || len(all) > maxEntries {
			return nil, fmt.Errorf("files/list_folder: more than %d entries; name narrower folders", maxEntries)
		}
		cursor := out.Cursor
		if cursor == "" {
			return nil, fmt.Errorf("files/list_folder: Dropbox said there was more without a cursor")
		}
		out.Entries, out.Cursor, out.HasMore = nil, "", false
		if err := c.rpc(ctx, "files/list_folder/continue", map[string]any{"cursor": cursor}, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Entries...)
	}
	return all, nil
}

// getMetadata reads one file or folder by path or ID.
func getMetadata(ctx context.Context, c *client, p string) (*entry, error) {
	var out entry
	if err := c.rpc(ctx, "files/get_metadata", map[string]any{"path": p}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// listSharedFolders reads every shared and team folder the account belongs to.
func listSharedFolders(ctx context.Context, c *client) ([]sharedFolder, error) {
	var out struct {
		Entries []sharedFolder `json:"entries"`
		Cursor  string         `json:"cursor"`
	}
	if err := c.rpc(ctx, "sharing/list_folders", map[string]any{"limit": 1000}, &out); err != nil {
		return nil, err
	}
	all := out.Entries
	for page := 1; out.Cursor != ""; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("sharing/list_folders: more than %d pages", maxPages)
		}
		cursor := out.Cursor
		out.Entries, out.Cursor = nil, ""
		if err := c.rpc(ctx, "sharing/list_folders/continue", map[string]any{"cursor": cursor}, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Entries...)
	}
	return all, nil
}

// folderAccess is who a shared folder is shared with: the display names of the people and the names of the groups, sorted, and whether the whole team is one of them.
type folderAccess struct {
	users, groups []string
	wholeTeam     bool
}

// groupMember is a group that a shared folder is shared with.
type groupMember struct {
	AccessType tagged `json:"access_type"`
	Group      struct {
		GroupName      string `json:"group_name"`
		ManagementType tagged `json:"group_management_type"`
		Type           tagged `json:"group_type"`
		SameTeam       bool   `json:"same_team"`
	} `json:"group"`
}

// wholeTeam reports whether the group is the one of everybody on the account's team, which Dropbox keeps itself, and may read the folder. A group's name says nothing, as anybody may choose one.
func (g *groupMember) wholeTeam() bool {
	return g.Group.SameTeam && g.Group.ManagementType.Tag == "system_managed" && g.Group.Type.Tag == "team" &&
		slices.Contains([]string{"owner", "editor", "viewer", "viewer_no_comment"}, g.AccessType.Tag)
}

// folderMembers reads who a shared folder is shared with. Invitees, who are known only by email address, are never decoded.
func folderMembers(ctx context.Context, c *client, sharedFolderID string) (*folderAccess, error) {
	type page struct {
		Users []struct {
			User struct {
				DisplayName string `json:"display_name"`
			} `json:"user"`
		} `json:"users"`
		Groups []groupMember `json:"groups"`
		Cursor string        `json:"cursor"`
	}
	var users, groups []string
	wholeTeam := false
	var out page
	if err := c.rpc(ctx, "sharing/list_folder_members", map[string]any{"shared_folder_id": sharedFolderID, "limit": 1000}, &out); err != nil {
		return nil, fmt.Errorf("reading the members of shared folder %s: %w", sharedFolderID, err)
	}
	for n := 1; ; n++ {
		for _, u := range out.Users {
			if name := oneLine(u.User.DisplayName); name != "" {
				users = append(users, name)
			}
		}
		for _, g := range out.Groups {
			wholeTeam = wholeTeam || g.wholeTeam()
			if name := oneLine(g.Group.GroupName); name != "" {
				groups = append(groups, name)
			}
		}
		if out.Cursor == "" {
			break
		}
		if n >= maxPages {
			return nil, fmt.Errorf("sharing/list_folder_members: more than %d pages", maxPages)
		}
		cursor := out.Cursor
		out = page{}
		if err := c.rpc(ctx, "sharing/list_folder_members/continue", map[string]any{"cursor": cursor}, &out); err != nil {
			return nil, fmt.Errorf("reading the members of shared folder %s: %w", sharedFolderID, err)
		}
	}
	slices.Sort(users)
	slices.Sort(groups)
	return &folderAccess{slices.Compact(users), slices.Compact(groups), wholeTeam}, nil
}

// publicLinks reads the account's shared links and returns the URL of each file link anyone may open, by file ID and by lower-case path.
func publicLinks(ctx context.Context, c *client) (map[string]string, error) {
	links := map[string]string{}
	arg := map[string]any{}
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("sharing/list_shared_links: more than %d pages", maxPages)
		}
		var out struct {
			Links   []sharedLink `json:"links"`
			HasMore bool         `json:"has_more"`
			Cursor  string       `json:"cursor"`
		}
		if err := c.rpc(ctx, "sharing/list_shared_links", arg, &out); err != nil {
			return nil, fmt.Errorf("reading shared links: %w", err)
		}
		for i := range out.Links {
			l := &out.Links[i]
			if l.Tag != "file" || !l.public() {
				continue
			}
			u, err := url.Parse(l.URL)
			if err != nil || u.Scheme != "https" || u.User != nil || !dropboxHost(u.Hostname()) {
				continue
			}
			if fileIDPattern.MatchString(l.ID) {
				links[l.ID] = l.URL
			}
			if l.PathLower != "" {
				links[l.PathLower] = l.URL
			}
		}
		if !out.HasMore || out.Cursor == "" {
			return links, nil
		}
		arg = map[string]any{"cursor": out.Cursor}
	}
}

// dropboxHost reports whether a shared link points at Dropbox itself.
func dropboxHost(host string) bool {
	host = strings.ToLower(host)
	return host == "dropbox.com" || strings.HasSuffix(host, ".dropbox.com")
}

// webURL is the address of a path in the Dropbox web app: a folder's page, or a file's preview.
func webURL(kind, pathDisplay string) string {
	parts := strings.Split(strings.TrimPrefix(pathDisplay, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	prefix := "https://www.dropbox.com/home/"
	if kind == "file" {
		prefix = "https://www.dropbox.com/preview/"
	}
	return prefix + strings.Join(parts, "/")
}
