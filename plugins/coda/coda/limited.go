package coda

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// closedReason says what opens a text when Coda does not tell the token whom its doc is shared with.
const closedReason = "Coda does not tell this token whom the doc is shared with. Use a token of a user who may see that, or one that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// emailDomain is the part of an address after the @. The address itself is dropped as it is decoded.
type emailDomain string

func (d *emailDomain) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	_, domain, _ := strings.Cut(s, "@")
	*d = emailDomain(domain)
	return nil
}

// permission is one entry of a doc's sharing list. The people it names are not decoded.
type permission struct {
	Access    string `json:"access"`
	Principal struct {
		Type        string `json:"type"`
		Domain      string `json:"domain"`
		WorkspaceID string `json:"workspaceId"`
	} `json:"principal"`
}

// limited reports whether only some may see a doc: it is shared neither with its workspace, nor with its owner's email domain, nor with anyone. With told false Coda does not say.
func limited(ctx context.Context, c *client, d *doc) (limited, told bool, err error) {
	open := false
	err = list(ctx, c, docPath(d.ID)+"/acl/permissions", nil, func(items []permission) error {
		for _, p := range items {
			if p.Access == "" || p.Access == "none" {
				continue
			}
			switch p.Principal.Type {
			case "anyone":
				open = true
			case "workspace":
				open = open || p.Principal.WorkspaceID != "" && p.Principal.WorkspaceID == d.workspaceID()
			case "domain":
				open = open || p.Principal.Domain != "" && strings.EqualFold(p.Principal.Domain, string(d.OwnerDomain))
			}
		}
		return nil
	})
	if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound {
		return false, false, nil
	}
	if err != nil {
		return true, false, fmt.Errorf("reading whom Coda doc %s is shared with: %w", d.ID, err)
	}
	return !open, true, nil
}

// visible is what a tool, a trigger and a preview ask before they touch a doc. One that only some may see is answered for with absent, as if it were not there.
func visible(ctx context.Context, c *client, config *Config, docID string, absent error) error {
	if config.IncludeLimited {
		return nil
	}
	var d doc
	if err := c.get(ctx, docPath(docID), nil, &d); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return absent
		}
		return fmt.Errorf("reading Coda doc %s: %w", docID, err)
	}
	hidden, _, err := limited(ctx, c, &d)
	switch {
	case err != nil:
		return err
	case hidden:
		return absent
	}
	return nil
}

// leaveOut takes the docs that only some may see out of docs and returns them apart. Among the kept ones, untold holds the IDs of those Coda does not tell about.
func leaveOut(ctx context.Context, c *client, docs []doc) (kept, left []doc, untold map[string]bool, err error) {
	untold = map[string]bool{}
	for i := range docs {
		hidden, told, err := limited(ctx, c, &docs[i])
		if err != nil {
			return nil, nil, nil, err
		}
		if !told {
			untold[docs[i].ID] = true
		}
		if hidden {
			left = append(left, docs[i])
		} else {
			kept = append(kept, docs[i])
		}
	}
	return kept, left, untold, nil
}

// letGo names the docs left out, with a workspace and folder that nothing else is in. Marmot keeps what a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone.
func (b *builder) letGo(ctx context.Context, left []doc) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for i := range left {
		d := &left[i]
		for _, a := range []struct{ assetType, id string }{{docType, d.ID}, {folderType, d.folderID()}, {workspaceType, d.workspaceID()}} {
			if !idPattern.MatchString(a.id) {
				continue
			}
			mrn := b.mrn(a.assetType, a.id)
			if !b.seen[mrn] {
				b.seen[mrn] = true
				b.result.Assets = append(b.result.Assets, pluginsdk.Asset{MRN: &mrn, Type: a.assetType, Providers: []string{provider}, AttachOnly: true})
			}
		}
	}
}
