package sharepoint

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// discovery reads what the config names and turns it into assets, CONTAINS edges and documentation.
type discovery struct {
	config *Config
	client *client
	now    time.Time

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	docs    []pluginsdk.Documentation

	// sites maps a site id to its MRN, so a site named in sites and again as a team's site is read once.
	sites map[string]string
	// drives holds the drives already read, for the same reason.
	drives map[string]bool
	// owners caches each group's owners.
	owners map[string][]string
	// files counts the folders and files listed, against max_files.
	files int
	// left are the assets that only some of a team or site may see.
	left []leftOut
	// limits is nil when the pipeline takes in what only some may see.
	limits *limits
	// shared says that the app sees only the sites that somebody shared with it.
	shared bool
	// untold counts what Graph does not say who may see.
	untold    int
	stats     []pluginsdk.Statistic
	truncated bool
}

func newDiscovery(config *Config, c *client) *discovery {
	d := &discovery{config: config, client: c, now: time.Now(), sites: map[string]string{}, drives: map[string]bool{}, owners: map[string][]string{}}
	if !config.IncludeLimited {
		d.limits = newLimits(c, true)
	}
	return d
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	return &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.lineage, Documentation: d.docs, Statistics: d.stats}
}

func (d *discovery) run(ctx context.Context) error {
	if d.limits != nil {
		var err error
		if d.shared, err = d.client.selected(ctx); err != nil {
			return err
		}
	}
	for _, ref := range d.config.Sites {
		path, err := siteRef(ref)
		if err != nil {
			return err
		}
		s, err := d.client.getSite(ctx, path)
		if err != nil {
			return err
		}
		if _, err := d.addSite(ctx, s); err != nil {
			return err
		}
	}
	for _, id := range d.config.Teams {
		if err := d.addTeam(ctx, strings.ToLower(id)); err != nil {
			return err
		}
	}
	for _, id := range d.config.Drives {
		var drv drive
		if _, err := d.client.do(ctx, http.MethodGet, "/drives/"+id, nil, &drv); err != nil {
			return fmt.Errorf("reading drive %s: %w", id, err)
		}
		if err := d.addDrive(ctx, &drv, nil, "", nil); err != nil {
			return err
		}
	}
	if d.truncated {
		log.Warn().Int("max_files", d.config.MaxFiles).Msg("Stopped listing folders and files at max_files; raise it to catalog the rest")
	}
	if len(d.left) > 0 {
		log.Info().Int("items", len(d.left)).Msg("Left out what only some people may see, private and shared channels and pages that are not published")
	}
	if d.untold > 0 {
		log.Warn().Int("items", d.untold).Msg("Microsoft Graph does not say who may see some libraries, folders, files, lists and pages. Search and assistants leave the texts of those pages closed, and the metadata of each says what opens it")
	}
	return nil
}

func (d *discovery) contains(parent, child string) {
	if parent != "" && child != "" && parent != child {
		d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
	}
}

// addSite catalogues a site with its libraries, lists and pages, once per run, and returns its MRN.
func (d *discovery) addSite(ctx context.Context, s *site) (string, error) {
	if mrn, ok := d.sites[s.ID]; ok {
		return mrn, nil
	}
	mrn := d.config.AssetMRN(siteType, providerSharePoint, s.ID)
	d.sites[s.ID] = mrn

	drives, err := list[drive](ctx, d.client, "/sites/"+s.ID+"/drives")
	if err != nil {
		return "", fmt.Errorf("listing the libraries of site %s: %w", s.ID, err)
	}
	// A group site's libraries are owned by its Microsoft 365 group, whose owners own the site.
	groupID := ""
	for _, drv := range drives {
		if g := drv.Owner.Group; g != nil && uuidPattern.MatchString(g.ID) {
			groupID = strings.ToLower(g.ID)
			break
		}
	}
	var owners []string
	if groupID != "" && d.config.IncludeOwners {
		if owners, err = d.groupOwners(ctx, groupID); err != nil {
			return "", err
		}
	}

	metadata := map[string]any{}
	putIf(metadata, "site_id", s.ID)
	putIf(metadata, "hostname", strings.ToLower(s.SiteCollection.Hostname))
	putIf(metadata, "name", s.Name)
	putIf(metadata, "group_id", groupID)
	putIf(metadata, "owners", owners)
	putIf(metadata, "url", s.WebURL)
	d.assets = append(d.assets, d.asset(siteType, providerSharePoint, mrn, s.title(), s.Description, s.WebURL, metadata))

	for i := range drives {
		if err := d.addDrive(ctx, &drives[i], s, mrn, owners); err != nil {
			return "", err
		}
	}
	if d.config.IncludeLists {
		if err := d.addLists(ctx, s, mrn); err != nil {
			return "", err
		}
	}
	if d.config.IncludePages {
		if err := d.addPages(ctx, s, mrn); err != nil {
			return "", err
		}
	}
	return mrn, nil
}

// addDrive catalogues a document library or a OneDrive, and the folders and files in it.
func (d *discovery) addDrive(ctx context.Context, drv *drive, s *site, siteMRN string, siteOwners []string) error {
	if !driveIDPattern.MatchString(drv.ID) {
		return fmt.Errorf("Graph returned the drive id %q, which is not one", drv.ID)
	}
	if d.drives[drv.ID] {
		return nil
	}
	d.drives[drv.ID] = true
	provider := providerSharePoint
	if drv.DriveType == "business" || drv.DriveType == "personal" {
		provider = providerOneDrive
	}
	mrn := d.config.AssetMRN(libraryType, provider, drv.ID)

	metadata := map[string]any{}
	putIf(metadata, "drive_id", drv.ID)
	putIf(metadata, "drive_type", drv.DriveType)
	if s != nil {
		putIf(metadata, "site_id", s.ID)
		putIf(metadata, "site", s.title())
	}
	putIf(metadata, "created_by", drv.CreatedBy.name())
	if d.config.IncludeOwners {
		owners := siteOwners
		if owner := drv.Owner.User; s == nil && owner != nil && owner.DisplayName != "" {
			owners = []string{oneLine(owner.DisplayName)}
		}
		putIf(metadata, "owners", owners)
	}
	putIf(metadata, "url", drv.WebURL)
	name := oneLine(drv.Name)
	if name == "" {
		name = drv.ID
	}
	var lib *libraryLimits
	if d.limits != nil {
		siteID := ""
		if s != nil {
			siteID = s.ID
		}
		var err error
		if lib, err = d.limits.library(ctx, drv.ID, siteID); err != nil {
			return err
		}
	}
	top := folder{id: "root", mrn: mrn}
	if lib != nil && lib.sight == unknown {
		d.untold++
	}
	if lib != nil && lib.sight == limited {
		d.leaveOut(mrn, libraryType, provider)
		top.mrn, top.hidden = siteMRN, true
	} else {
		d.assets = append(d.assets, d.asset(libraryType, provider, mrn, name, drv.Description, drv.WebURL, metadata))
		d.contains(siteMRN, mrn)
	}

	if d.config.IncludeFiles {
		return d.walk(ctx, drv.ID, provider, top, lib)
	}
	return nil
}

func (d *discovery) leaveOut(mrn, assetType, provider string) {
	d.left = append(d.left, leftOut{mrn, assetType, provider})
}

// folder is a folder to list, with the asset that holds what is in it: its own, or that of the nearest thing above it which everyone may see. Below a hidden folder neither paths nor links are kept, as they name it.
type folder struct {
	id, path, mrn string
	hidden        bool
}

// walk lists a drive's folders breadth first and catalogues every folder and file, up to max_files. A folder that cannot be listed fails the run.
func (d *discovery) walk(ctx context.Context, driveID, provider string, top folder, lib *libraryLimits) error {
	queue := []folder{top}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		children, err := list[driveItem](ctx, d.client, fmt.Sprintf("/drives/%s/items/%s/children?$top=%d", driveID, f.id, pageSize))
		if err != nil {
			return fmt.Errorf("listing folder %q of drive %s: %w", "/"+f.path, driveID, err)
		}
		for i := range children {
			item := &children[i]
			if item.Deleted != nil {
				continue
			}
			if !itemIDPattern.MatchString(item.ID) {
				return fmt.Errorf("Graph returned the drive item id %q, which is not one", item.ID)
			}
			if d.files >= d.config.MaxFiles {
				d.truncated = true
				return nil
			}
			d.files++
			name := oneLine(item.Name)
			path := name
			if f.path != "" {
				path = f.path + "/" + name
			}
			seen := everyone
			if lib != nil {
				if seen, err = d.limits.item(ctx, lib, item.ID); err != nil {
					return err
				}
			}
			if seen.untold() {
				d.untold++
			}
			if seen == limited {
				if item.Folder != nil {
					d.leaveOut(d.config.AssetMRN(folderType, provider, driveID, item.ID), folderType, provider)
					queue = append(queue, folder{id: item.ID, path: path, mrn: f.mrn, hidden: true})
				} else {
					d.leaveOut(d.config.AssetMRN(fileType, provider, driveID, item.ID), fileType, provider)
				}
				continue
			}
			shown := path
			if f.hidden {
				shown, item.WebURL = "", ""
			}
			if item.Folder != nil {
				mrn := d.addFolder(driveID, provider, item, shown)
				d.contains(f.mrn, mrn)
				queue = append(queue, folder{id: item.ID, path: path, mrn: mrn, hidden: f.hidden})
				continue
			}
			d.contains(f.mrn, d.addFile(driveID, provider, item, shown))
		}
	}
	return nil
}

func (d *discovery) addFolder(driveID, provider string, item *driveItem, path string) string {
	mrn := d.config.AssetMRN(folderType, provider, driveID, item.ID)
	metadata := map[string]any{}
	putIf(metadata, "drive_id", driveID)
	putIf(metadata, "item_id", item.ID)
	if path != "" {
		metadata["path"] = "/" + path
	}
	putIf(metadata, "created_by", item.CreatedBy.name())
	putIf(metadata, "url", item.WebURL)
	d.assets = append(d.assets, d.asset(folderType, provider, mrn, oneLine(item.Name), item.Description, item.WebURL, metadata))
	return mrn
}

func (d *discovery) addFile(driveID, provider string, item *driveItem, path string) string {
	mrn := d.config.AssetMRN(fileType, provider, driveID, item.ID)
	mime := ""
	if item.File != nil {
		mime = item.File.MimeType
	}
	author := item.CreatedBy.name()
	metadata := map[string]any{}
	putIf(metadata, "drive_id", driveID)
	putIf(metadata, "item_id", item.ID)
	if path != "" {
		metadata["path"] = "/" + path
	}
	putIf(metadata, "mime_type", mime)
	putIf(metadata, "file_type", kindOf(mime, item.Name))
	putIf(metadata, "author", author)
	putIf(metadata, "modified_by", item.LastModifiedBy.name())
	putIf(metadata, "created_at", item.CreatedDateTime)
	putIf(metadata, "modified_at", item.LastModifiedDateTime)
	if d.config.IncludeOwners && author != "" {
		metadata["owners"] = []string{author}
	}
	putIf(metadata, "url", item.WebURL)
	d.assets = append(d.assets, d.asset(fileType, provider, mrn, oneLine(item.Name), item.Description, item.WebURL, metadata))
	return mrn
}

// addLists catalogues a site's lists, without its document libraries, which are drives, and without hidden lists.
func (d *discovery) addLists(ctx context.Context, s *site, siteMRN string) error {
	lists, err := list[spList](ctx, d.client, "/sites/"+s.ID+"/lists")
	if err != nil {
		return fmt.Errorf("listing the lists of site %s: %w", s.ID, err)
	}
	for _, l := range lists {
		if l.List.Hidden || l.List.Template == "documentLibrary" {
			continue
		}
		if !uuidPattern.MatchString(l.ID) {
			return fmt.Errorf("Graph returned the list id %q, which is not one", l.ID)
		}
		if d.limits != nil {
			seen, err := d.limits.list(ctx, s.ID, l.ID)
			if err != nil {
				return err
			}
			if seen.untold() {
				d.untold++
			}
			if seen == limited {
				d.leaveOut(d.config.AssetMRN(listType, providerSharePoint, strings.ToLower(l.ID)), listType, providerSharePoint)
				continue
			}
		}
		cols, err := list[column](ctx, d.client, "/sites/"+s.ID+"/lists/"+l.ID+"/columns")
		if err != nil {
			return fmt.Errorf("reading the columns of list %s: %w", l.ID, err)
		}
		var fields []map[string]any
		for i := range cols {
			c := &cols[i]
			if c.Hidden {
				continue
			}
			field := map[string]any{
				"column_name":      oneLine(c.DisplayName),
				"data_type":        c.dataType(),
				"ordinal_position": len(fields) + 1,
				"internal_name":    c.Name,
				"is_nullable":      !c.Required,
			}
			if desc := oneLine(c.Description); desc != "" {
				field["comment"] = desc
			}
			if c.ReadOnly {
				field["read_only"] = true
			}
			fields = append(fields, field)
		}
		mrn := d.config.AssetMRN(listType, providerSharePoint, strings.ToLower(l.ID))
		creator := l.CreatedBy.name()
		metadata := map[string]any{}
		putIf(metadata, "list_id", strings.ToLower(l.ID))
		putIf(metadata, "site_id", s.ID)
		putIf(metadata, "site", s.title())
		putIf(metadata, "template", l.List.Template)
		putIf(metadata, "column_count", len(fields))
		putIf(metadata, "created_by", creator)
		if d.config.IncludeOwners && creator != "" {
			metadata["owners"] = []string{creator}
		}
		putIf(metadata, "url", l.WebURL)
		name := oneLine(l.DisplayName)
		if name == "" {
			name = oneLine(l.Name)
		}
		asset := d.asset(listType, providerSharePoint, mrn, name, l.Description, l.WebURL, metadata)
		setColumns(&asset, fields)
		d.assets = append(d.assets, asset)
		d.contains(siteMRN, mrn)
	}
	return nil
}

// addPages catalogues a site's modern pages and, with include_page_content, their text as documentation. A page whose content cannot be read fails the run, so its documentation is never wiped by a partial read.
func (d *discovery) addPages(ctx context.Context, s *site, siteMRN string) error {
	pages, err := list[sitePage](ctx, d.client, "/sites/"+s.ID+"/pages/microsoft.graph.sitePage")
	if err != nil {
		return fmt.Errorf("listing the pages of site %s: %w", s.ID, err)
	}
	for i := range pages {
		p := &pages[i]
		if !uuidPattern.MatchString(p.ID) {
			return fmt.Errorf("Graph returned the page id %q, which is not one", p.ID)
		}
		mrn := d.config.AssetMRN(pageType, providerSharePoint, strings.ToLower(p.ID))
		seen := everyone
		if p.published() && d.limits != nil {
			if seen, err = d.limits.page(ctx, s.ID, p); err != nil {
				return err
			}
		}
		if seen.untold() {
			d.untold++
		}
		if seen == limited || !p.published() {
			d.leaveOut(mrn, pageType, providerSharePoint)
			continue
		}
		author := p.CreatedBy.name()
		metadata := map[string]any{}
		putIf(metadata, "page_id", strings.ToLower(p.ID))
		putIf(metadata, "site_id", s.ID)
		putIf(metadata, "site", s.title())
		putIf(metadata, "file_name", p.Name)
		putIf(metadata, "page_layout", p.PageLayout)
		putIf(metadata, "author", author)
		putIf(metadata, "modified_by", p.LastModifiedBy.name())
		if d.config.IncludeOwners && author != "" {
			metadata["owners"] = []string{author}
		}
		putIf(metadata, "url", p.WebURL)
		name := oneLine(p.Title)
		if name == "" {
			name = oneLine(p.Name)
		}
		d.assets = append(d.assets, d.asset(pageType, providerSharePoint, mrn, name, p.Description, p.WebURL, metadata))
		d.contains(siteMRN, mrn)

		if !d.config.IncludePageContent {
			continue
		}
		full, err := readPage(ctx, d.client, s.ID, p.ID)
		if err != nil {
			return err
		}
		if text := strings.TrimSpace(full.text()); text != "" {
			d.docs = append(d.docs, pluginsdk.Documentation{MRN: mrn, Content: capText(text, maxContentBytes), Source: providerSharePoint})
			// With Sites.Selected Graph gives the app only the sites that somebody shared with it.
			if seen == everyone || d.shared && (seen == most || seen == unknown) {
				d.stats = append(d.stats, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
			} else {
				metadata["text_closed_reason"] = closedReason
			}
		}
	}
	return nil
}

func readPage(ctx context.Context, c *client, siteID, pageID string) (*sitePage, error) {
	var page sitePage
	if _, err := c.do(ctx, http.MethodGet, "/sites/"+siteID+"/pages/"+pageID+"/microsoft.graph.sitePage?$expand=canvasLayout", nil, &page); err != nil {
		return nil, fmt.Errorf("reading the content of page %s: %w", pageID, err)
	}
	return &page, nil
}

// addTeam catalogues a team, its channels and, with include_team_sites, its SharePoint site.
func (d *discovery) addTeam(ctx context.Context, id string) error {
	var t team
	if _, err := d.client.do(ctx, http.MethodGet, "/teams/"+id, nil, &t); err != nil {
		return fmt.Errorf("reading team %s: %w", id, err)
	}
	channels, err := list[channel](ctx, d.client, "/teams/"+id+"/channels")
	if err != nil {
		return fmt.Errorf("listing the channels of team %s: %w", id, err)
	}
	var owners []string
	if d.config.IncludeOwners {
		if owners, err = d.groupOwners(ctx, id); err != nil {
			return err
		}
	}
	mrn := d.config.AssetMRN(teamType, providerTeams, id)
	siteMRN, siteID := "", ""
	if d.config.IncludeTeamSites {
		s, err := d.client.getSite(ctx, teamSitePath(id))
		if err != nil {
			return fmt.Errorf("team %s: %w", id, err)
		}
		siteID = s.ID
		if siteMRN, err = d.addSite(ctx, s); err != nil {
			return err
		}
	}

	name := oneLine(t.DisplayName)
	metadata := map[string]any{}
	putIf(metadata, "team_id", id)
	putIf(metadata, "visibility", t.Visibility)
	putIf(metadata, "is_archived", t.IsArchived)
	putIf(metadata, "site_id", siteID)
	putIf(metadata, "owners", owners)
	putIf(metadata, "url", t.WebURL)
	d.assets = append(d.assets, d.asset(teamType, providerTeams, mrn, name, t.Description, t.WebURL, metadata))
	d.contains(mrn, siteMRN)

	for _, ch := range channels {
		if !channelIDPattern.MatchString(ch.ID) {
			return fmt.Errorf("Graph returned the channel id %q, which is not one", ch.ID)
		}
		if !ch.forWholeTeam() {
			d.leaveOut(d.config.AssetMRN(channelType, providerTeams, ch.ID), channelType, providerTeams)
			continue
		}
		cm := d.config.AssetMRN(channelType, providerTeams, ch.ID)
		md := map[string]any{}
		putIf(md, "channel_id", ch.ID)
		putIf(md, "team_id", id)
		putIf(md, "team", name)
		putIf(md, "membership_type", ch.MembershipType)
		putIf(md, "is_archived", ch.IsArchived)
		putIf(md, "created_at", ch.CreatedDateTime)
		putIf(md, "url", ch.WebURL)
		d.assets = append(d.assets, d.asset(channelType, providerTeams, cm, oneLine(ch.DisplayName), ch.Description, ch.WebURL, md))
		d.contains(mrn, cm)
	}
	return nil
}

// asset builds one asset with the pipeline's tags and external links.
func (d *discovery) asset(assetType, provider, mrn, name, description, link string, metadata map[string]any) pluginsdk.Asset {
	if name == "" {
		name = "Untitled"
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: d.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if desc := oneLine(description); desc != "" {
		asset.Description = &desc
	}
	if strings.HasPrefix(link, "https://") {
		label := "Open in " + provider
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: label, Icon: "mdi:open-in-new", URL: link})
	}
	for _, l := range d.config.ExternalLinks {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: l.Name, Icon: l.Icon, URL: l.URL})
	}
	return asset
}

// setColumns attaches columns in the shape Marmot's other plugins use: a JSON array under the schema's "columns" key.
func setColumns(asset *pluginsdk.Asset, fields []map[string]any) {
	if len(fields) == 0 {
		return
	}
	asset.Schema = map[string]string{"columns": mustString(fields)}
}

// kindOf is the broad kind of a file, in the vocabulary the Google Drive plugin uses.
func kindOf(mimeType, name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown"):
		return "Document"
	case mimeType == "":
		return ""
	case strings.Contains(mimeType, "spreadsheet") || strings.Contains(mimeType, "excel"):
		return "Spreadsheet"
	case strings.Contains(mimeType, "presentation") || strings.Contains(mimeType, "powerpoint"):
		return "Presentation"
	case strings.HasPrefix(mimeType, "image/"):
		return "Image"
	case strings.HasPrefix(mimeType, "video/"):
		return "Video"
	case strings.HasPrefix(mimeType, "audio/"):
		return "Audio"
	case strings.Contains(mimeType, "pdf"), strings.Contains(mimeType, "document"),
		strings.Contains(mimeType, "word"), strings.HasPrefix(mimeType, "text/"):
		return "Document"
	default:
		return "Other"
	}
}

// putIf writes a metadata key only when the value carries information.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case int:
		if v == 0 {
			return
		}
	case bool:
		if !v {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}
