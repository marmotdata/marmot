package clickup

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// closedReason says what opens a text when ClickUp does not say that everybody may see its list.
const closedReason = "ClickUp does not tell this token that everyone in the workspace may see the list, or says that its space is private. Use a token of a user who may see who it is shared with, or one that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// named reports whether the config names the space, which catalogues it even when it is private.
func (c *Config) named(s *space) bool { return slices.Contains(c.Spaces, string(s.ID)) }

// limited reports whether a folder or list is shared with only some of the workspace, in itself or through a folder around it. With told false ClickUp does not say.
func limited(ctx context.Context, c *client, s *space, kind, id string) (hidden, told bool, err error) {
	var out struct {
		Data struct {
			Private       *bool `json:"private"`
			ParentPrivate *bool `json:"parent_private"`
		} `json:"data"`
	}
	err = c.getV3(ctx, "/workspaces/"+string(s.team.ID)+"/"+kind+"/"+id+"/acls", &out)
	switch statusOf(err) {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("reading who may see ClickUp %s %s: %w", kind, id, err)
	}
	own, parent := out.Data.Private, out.Data.ParentPrivate
	// In a private space that the config names, a private parent may be the space alone.
	hidden = own != nil && *own || parent != nil && *parent && !s.Private
	return hidden, own != nil && (parent != nil || s.Private), nil
}

// leftOut are the spaces, folders and lists a run leaves out, and closed the lists whose texts stay closed.
type leftOut struct {
	spaces  []space
	folders []folder
	lists   []list
	closed  map[string]bool
	// untoldFolders and untoldLists count those ClickUp says too little of.
	untoldFolders, untoldLists int
}

// leaveOutSpaces takes the private spaces that the config does not name out of spaces.
func (l *leftOut) leaveOutSpaces(config *Config, spaces []space) []space {
	var kept []space
	for _, s := range spaces {
		if s.Private && !config.IncludeLimited && !config.named(&s) {
			l.spaces = append(l.spaces, s)
		} else {
			kept = append(kept, s)
		}
	}
	return kept
}

// leaveOutFolders takes the private folders out of folders, with the ones nested in them. ClickUp is asked once per folder.
func (l *leftOut) leaveOutFolders(ctx context.Context, c *client, config *Config, folders []folder) ([]folder, error) {
	if config.IncludeLimited {
		return folders, nil
	}
	gone := map[flexString]bool{}
	for i := range folders {
		hidden, told, err := limited(ctx, c, folders[i].space, "folder", string(folders[i].ID))
		if err != nil {
			return nil, err
		}
		if folders[i].untold = !told; !told {
			l.untoldFolders++
		}
		if hidden {
			gone[folders[i].ID] = true
		}
	}
	// A parent may be listed after what it holds, so this goes round until nothing more goes.
	for more := true; more; {
		more = false
		for _, f := range folders {
			if !gone[f.ID] && gone[f.ParentFolder] {
				gone[f.ID], more = true, true
			}
		}
	}
	var kept []folder
	for _, f := range folders {
		if gone[f.ID] {
			l.folders = append(l.folders, f)
		} else {
			kept = append(kept, f)
		}
	}
	return kept, nil
}

// leaveOutLists takes the private lists out of lists. ClickUp is asked once per list. One it does not tell about stays, as a login that may not ask would otherwise lose every list.
func (l *leftOut) leaveOutLists(ctx context.Context, c *client, config *Config, lists []list) ([]list, error) {
	if config.IncludeLimited {
		return lists, nil
	}
	l.closed = map[string]bool{}
	var kept []list
	for i := range lists {
		li := &lists[i]
		hidden, told, err := limited(ctx, c, li.space, "list", string(li.ID))
		if err != nil {
			return nil, err
		}
		if hidden {
			l.lists = append(l.lists, *li)
			continue
		}
		if !told || li.folder != nil && li.folder.untold {
			l.untoldLists++
			li.closed = true
		}
		// The config can name a private space to have it catalogued, which opens nothing.
		if li.closed = li.closed || li.space.Private; li.closed {
			l.closed[string(li.ID)] = true
		}
		kept = append(kept, *li)
	}
	return kept, nil
}

// sayWhoMaySee marks the texts that everybody may see, and says on the list of any other what opens it.
func (l *leftOut) sayWhoMaySee(b *builder) {
	closed := map[string]bool{}
	for _, d := range b.result.Documentation {
		if id := d.MRN[strings.LastIndex(d.MRN, "/")+1:]; l.closed[id] {
			closed[d.MRN] = true
			continue
		}
		b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: d.MRN, MetricName: openMark, Value: 1})
	}
	for i := range b.result.Assets {
		if closed[*b.result.Assets[i].MRN] {
			b.result.Assets[i].Metadata["text_closed_reason"] = closedReason
		}
	}
	if l.untoldFolders+l.untoldLists > 0 {
		log.Warn().Int("folders", l.untoldFolders).Int("lists", l.untoldLists).Msg("ClickUp does not tell this token whether some folders and lists are private, so they stay in the catalog and a private one may be among them. Search and assistants do not read their descriptions")
	}
	if n := len(l.spaces) + len(l.folders) + len(l.lists); n > 0 {
		log.Info().Int("spaces", len(l.spaces)).Int("folders", len(l.folders)).Int("lists", len(l.lists)).Msg("Left out private spaces, folders and lists. Turn on include_limited to catalog them")
	}
}

// letGo names what was left out. Marmot keeps what a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone.
func (l *leftOut) letGo(ctx context.Context, b *builder) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	name := func(assetType string, id flexString) {
		mrn := b.mrn(assetType, string(id))
		if !b.seen[mrn] {
			b.seen[mrn] = true
			b.result.Assets = append(b.result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
	for _, s := range l.spaces {
		name(spaceType, s.ID)
	}
	for _, f := range l.folders {
		name(folderType, f.ID)
	}
	for _, li := range l.lists {
		name(listType, li.ID)
	}
}

// visible is what a tool, a trigger and a preview ask before they touch a list. A private one is answered for with absent, as if it were not there. One that ClickUp says too little of goes on.
func visible(ctx context.Context, c *client, config *Config, listID string, absent error) error {
	if config.IncludeLimited {
		return nil
	}
	var l struct {
		Folder struct {
			ID     flexString `json:"id"`
			Hidden bool       `json:"hidden"`
		} `json:"folder"`
		Space struct {
			ID flexString `json:"id"`
		} `json:"space"`
	}
	if err := c.get(ctx, "/list/"+listID, nil, &l); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return absent
		}
		return fmt.Errorf("reading ClickUp list %s: %w", listID, err)
	}
	teams, err := listTeams(ctx, c)
	if err != nil {
		return err
	}
	all := &Config{IncludeArchived: true}
	for i := range teams {
		spaces, err := listSpaces(ctx, c, all, &teams[i])
		if err != nil {
			return err
		}
		for j := range spaces {
			s := &spaces[j]
			if s.ID != l.Space.ID {
				continue
			}
			if s.Private && !config.named(s) {
				return absent
			}
			ask := [][2]string{{"list", listID}}
			// ClickUp keeps the lists of no folder in a hidden one.
			if !l.Folder.Hidden && idPattern.MatchString(string(l.Folder.ID)) {
				ask = append(ask, [2]string{"folder", string(l.Folder.ID)})
			}
			for _, a := range ask {
				hidden, _, err := limited(ctx, c, s, a[0], a[1])
				if err != nil {
					return err
				}
				if hidden {
					return absent
				}
			}
			return nil
		}
	}
	return nil
}

// noList is the answer for a list the token cannot see, or may not show.
func noList(listID string) error {
	return status.Errorf(codes.NotFound, "ClickUp has no list %s the token can see", listID)
}
