package sharepoint

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// The shapes below are the parts of Graph's resources the plugin reads, as the Microsoft Graph v1.0 reference and its OpenAPI description document them.

type identity struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

type identitySet struct {
	User        *identity `json:"user"`
	Group       *identity `json:"group"`
	Application *identity `json:"application"`
}

// name is who an identity set names: a person, else a group, else an application.
func (s identitySet) name() string {
	for _, i := range []*identity{s.User, s.Group, s.Application} {
		if i != nil && i.DisplayName != "" {
			return oneLine(i.DisplayName)
		}
	}
	return ""
}

type site struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DisplayName    string `json:"displayName"`
	Description    string `json:"description"`
	WebURL         string `json:"webUrl"`
	SiteCollection struct {
		Hostname string `json:"hostname"`
	} `json:"siteCollection"`
}

func (s *site) title() string {
	if s.DisplayName != "" {
		return oneLine(s.DisplayName)
	}
	return oneLine(s.Name)
}

type drive struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	WebURL      string      `json:"webUrl"`
	DriveType   string      `json:"driveType"`
	CreatedBy   identitySet `json:"createdBy"`
	Owner       identitySet `json:"owner"`
}

type driveItem struct {
	ID                   string      `json:"id"`
	Name                 string      `json:"name"`
	Description          string      `json:"description"`
	WebURL               string      `json:"webUrl"`
	ETag                 string      `json:"eTag"`
	Size                 int64       `json:"size"`
	CreatedDateTime      string      `json:"createdDateTime"`
	LastModifiedDateTime string      `json:"lastModifiedDateTime"`
	CreatedBy            identitySet `json:"createdBy"`
	LastModifiedBy       identitySet `json:"lastModifiedBy"`
	File                 *struct {
		MimeType string `json:"mimeType"`
	} `json:"file"`
	Folder *struct {
		ChildCount int `json:"childCount"`
	} `json:"folder"`
	Package *struct {
		Type string `json:"type"`
	} `json:"package"`
	Deleted *struct {
		State string `json:"state"`
	} `json:"deleted"`
	ParentReference struct {
		DriveID string `json:"driveId"`
		ID      string `json:"id"`
		Path    string `json:"path"`
	} `json:"parentReference"`
}

type spList struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	DisplayName string      `json:"displayName"`
	Description string      `json:"description"`
	WebURL      string      `json:"webUrl"`
	CreatedBy   identitySet `json:"createdBy"`
	List        struct {
		Hidden   bool   `json:"hidden"`
		Template string `json:"template"`
	} `json:"list"`
}

type column struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Hidden      bool   `json:"hidden"`
	ReadOnly    bool   `json:"readOnly"`
	Required    bool   `json:"required"`
	Indexed     bool   `json:"indexed"`
	Type        string `json:"type"`
	// The facet that is present says what kind of column it is.
	Text               *struct{} `json:"text"`
	Number             *struct{} `json:"number"`
	Boolean            *struct{} `json:"boolean"`
	DateTime           *struct{} `json:"dateTime"`
	Choice             *struct{} `json:"choice"`
	Lookup             *struct{} `json:"lookup"`
	PersonOrGroup      *struct{} `json:"personOrGroup"`
	Currency           *struct{} `json:"currency"`
	Calculated         *struct{} `json:"calculated"`
	HyperlinkOrPicture *struct{} `json:"hyperlinkOrPicture"`
	Geolocation        *struct{} `json:"geolocation"`
	Term               *struct{} `json:"term"`
	Thumbnail          *struct{} `json:"thumbnail"`
}

// dataType names a column's kind in upper case, from its type when Graph gives one and from its facet otherwise.
func (c *column) dataType() string {
	if c.Type != "" && c.Type != "unknownFutureValue" {
		return strings.ToUpper(c.Type)
	}
	for _, f := range []struct {
		set  bool
		name string
	}{
		{c.Text != nil, "TEXT"}, {c.Number != nil, "NUMBER"}, {c.Boolean != nil, "BOOLEAN"}, {c.DateTime != nil, "DATETIME"},
		{c.Choice != nil, "CHOICE"}, {c.Lookup != nil, "LOOKUP"}, {c.PersonOrGroup != nil, "USER"}, {c.Currency != nil, "CURRENCY"},
		{c.Calculated != nil, "CALCULATED"}, {c.HyperlinkOrPicture != nil, "URL"}, {c.Geolocation != nil, "GEOLOCATION"},
		{c.Term != nil, "TERM"}, {c.Thumbnail != nil, "THUMBNAIL"},
	} {
		if f.set {
			return f.name
		}
	}
	return "UNKNOWN"
}

type sitePage struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WebURL      string `json:"webUrl"`
	PageLayout  string `json:"pageLayout"`
	// PublishingState tells a published page from a draft, which only those who may edit the site see.
	PublishingState struct {
		Level string `json:"level"`
	} `json:"publishingState"`
	CreatedBy      identitySet `json:"createdBy"`
	LastModifiedBy identitySet `json:"lastModifiedBy"`
	CanvasLayout   *struct {
		HorizontalSections []struct {
			Columns []struct {
				Webparts []webPart `json:"webparts"`
			} `json:"columns"`
		} `json:"horizontalSections"`
		VerticalSection *struct {
			Webparts []webPart `json:"webparts"`
		} `json:"verticalSection"`
	} `json:"canvasLayout"`
}

type webPart struct {
	Type      string `json:"@odata.type"`
	InnerHTML string `json:"innerHtml"`
}

// published reports whether everyone who may read the site sees the page as it is. A published page with changes that are not published is a draft until they are.
func (p *sitePage) published() bool { return p.PublishingState.Level == "published" }

// text is the page's text web parts as plain text, in reading order: each horizontal section's columns, then the vertical section.
func (p *sitePage) text() string {
	if p.CanvasLayout == nil {
		return ""
	}
	var parts []string
	add := func(wps []webPart) {
		for _, wp := range wps {
			if wp.Type == "#microsoft.graph.textWebPart" && strings.TrimSpace(wp.InnerHTML) != "" {
				if t := htmlToText(wp.InnerHTML); t != "" {
					parts = append(parts, t)
				}
			}
		}
	}
	for _, s := range p.CanvasLayout.HorizontalSections {
		for _, c := range s.Columns {
			add(c.Webparts)
		}
	}
	if v := p.CanvasLayout.VerticalSection; v != nil {
		add(v.Webparts)
	}
	return strings.Join(parts, "\n\n")
}

type team struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Visibility  string `json:"visibility"`
	IsArchived  bool   `json:"isArchived"`
	WebURL      string `json:"webUrl"`
}

type channel struct {
	ID              string `json:"id"`
	DisplayName     string `json:"displayName"`
	Description     string `json:"description"`
	MembershipType  string `json:"membershipType"`
	IsArchived      bool   `json:"isArchived"`
	CreatedDateTime string `json:"createdDateTime"`
	WebURL          string `json:"webUrl"`
}

// forWholeTeam reports whether every member of the team sees the channel, which private and shared channels and those of a kind not known here are not known to be.
func (c *channel) forWholeTeam() bool { return c.MembershipType == "standard" }

type directoryObject struct {
	Type              string `json:"@odata.type"`
	ID                string `json:"id"`
	DisplayName       string `json:"displayName"`
	Mail              string `json:"mail"`
	UserPrincipalName string `json:"userPrincipalName"`
}

// pageSize is the $top asked of collections that take one; Graph pages the rest.
const pageSize = 200

// teamSitePath is the Graph path of a team's SharePoint site.
func teamSitePath(team string) string { return "/groups/" + strings.ToLower(team) + "/sites/root" }

func (c *client) getSite(ctx context.Context, path string) (*site, error) {
	var s site
	if _, err := c.do(ctx, http.MethodGet, path, nil, &s); err != nil {
		return nil, fmt.Errorf("reading the site: %w", err)
	}
	if !siteIDPattern.MatchString(s.ID) {
		return nil, fmt.Errorf("reading the site: Graph returned the site id %q, which is not one", s.ID)
	}
	return &s, nil
}

// groupOwners reads a Microsoft 365 group's owners once per run, named by display name or, without one, by sign-in name.
func (d *discovery) groupOwners(ctx context.Context, groupID string) ([]string, error) {
	if owners, ok := d.owners[groupID]; ok {
		return owners, nil
	}
	objects, err := list[directoryObject](ctx, d.client, "/groups/"+groupID+"/owners")
	if err != nil {
		return nil, fmt.Errorf("reading the owners of group %s: %w", groupID, err)
	}
	var owners []string
	for _, o := range objects {
		name := oneLine(o.DisplayName)
		if name == "" {
			name = oneLine(o.UserPrincipalName)
		}
		if name != "" {
			owners = append(owners, name)
		}
	}
	d.owners[groupID] = owners
	return owners, nil
}
