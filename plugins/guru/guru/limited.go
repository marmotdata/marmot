package guru

import (
	"context"
	"fmt"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// closedReason says what opens a text when Guru does not say that everybody may see its collection.
const closedReason = "Guru does not tell this token that the collection is shared with All Members. Share it with that group, use a user token of someone who may list the workspace's groups and the collection's access, or use an account that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// limits answers which collections only some may see. Guru lets everyone with access to a collection see all of its folders, so a folder is never narrower than its collection. It keeps its answers, so each run, tool call and poll has its own.
type limits struct {
	client *client
	// off is set by include_limited, and nothing is asked then.
	off    bool
	most   map[string]bool
	hidden map[string]bool
	// members holds Guru's own group of everybody, and open the collections shared with it.
	members map[string]bool
	open    map[string]bool
	// blind is set when Guru does not tell the token the size of its groups, and untold holds the collections it does not tell the access of.
	blind  bool
	untold map[string]bool
}

// groups finds the groups that hold more than half of the workspace. Everyone is in Guru's All Members group, so the largest group is as large as the workspace.
func (l *limits) groups(ctx context.Context) error {
	if l.most != nil || l.blind {
		return nil
	}
	// The members of a group are not decoded.
	groups, err := list[struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Modifiable *bool  `json:"modifiable"`
		Members    int    `json:"numberOfMembers"`
	}](ctx, l.client, "/groups", nil)
	if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound {
		l.blind = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing the groups: %w", err)
	}
	everyone := 0
	for _, g := range groups {
		everyone = max(everyone, g.Members)
	}
	if everyone == 0 {
		l.blind = true
		return nil
	}
	l.most, l.hidden, l.untold = map[string]bool{}, map[string]bool{}, map[string]bool{}
	l.members, l.open = map[string]bool{}, map[string]bool{}
	for _, g := range groups {
		l.most[g.ID] = g.Members*2 > everyone
		// Guru lets nobody change that group, so another one of the same name can be changed.
		l.members[g.ID] = g.Name == "All Members" && g.Modifiable != nil && !*g.Modifiable
	}
	return nil
}

// limited reports whether only some may see a collection: no group that holds more than half of the workspace has access to it. One that Guru does not tell about is not known to be.
func (l *limits) limited(ctx context.Context, collection string) (bool, error) {
	if l.off {
		return false, nil
	}
	if err := l.groups(ctx); err != nil {
		return true, err
	}
	if l.blind {
		return false, nil
	}
	if hidden, ok := l.hidden[collection]; ok {
		return hidden, nil
	}
	access, err := list[struct {
		GroupID string `json:"groupId"`
		Group   struct {
			ID string `json:"id"`
		} `json:"group"`
	}](ctx, l.client, "/collections/"+pathID(collection)+"/groups", nil)
	hidden := true
	switch s := statusOf(err); {
	case s == http.StatusForbidden || s == http.StatusNotFound:
		hidden, l.untold[collection] = false, true
	case err != nil:
		return true, fmt.Errorf("reading who may see collection %s: %w", collection, err)
	default:
		for _, a := range access {
			if l.most[a.GroupID] || l.most[a.Group.ID] {
				hidden = false
			}
			if l.members[a.GroupID] || l.members[a.Group.ID] {
				hidden, l.open[collection] = false, true
			}
		}
	}
	l.hidden[collection] = hidden
	return hidden, nil
}

// tells reports whether Guru said who may see a collection that limited was asked about.
func (l *limits) tells(collection string) bool { return l.off || !l.blind && !l.untold[collection] }

// everybody reports whether Guru says that everybody may see a collection that limited was asked about.
func (l *limits) everybody(collection string) bool { return l.off || l.open[collection] }

// letGo names the collections left out. Marmot keeps what a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, config *Config, left []string) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, id := range left {
		mrn := config.AssetMRN(collectionType, provider, id)
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: collectionType, Providers: []string{provider}, AttachOnly: true})
	}
}
