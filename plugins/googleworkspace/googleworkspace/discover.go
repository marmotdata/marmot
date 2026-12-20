package googleworkspace

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	admin "google.golang.org/api/admin/directory/v1"
	drive "google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
)

// Field masks: Google sends only these fields, so a response never carries more of a group, a user or a drive than the plugin reports.
const (
	groupFields      = "nextPageToken,groups(id,email,name,description,aliases,adminCreated)"
	memberFields     = "nextPageToken,members(id,email,type,status,role)"
	userFields       = "primaryEmail,name/fullName"
	orgUnitFields    = "organizationUnits(orgUnitId,orgUnitPath,description,parentOrgUnitId,parentOrgUnitPath)"
	driveListFields  = "nextPageToken,drives(id,name,createdTime,hidden,restrictions)"
	permissionFields = "nextPageToken,permissions(id,type,emailAddress,role,deleted)"
	folderFields     = "nextPageToken,files(id,name)"

	folderMimeType = "application/vnd.google-apps.folder"
	drivePageSize  = 100
)

// group is what is catalogued of a Google group.
type group struct {
	ID           string
	Email        string
	Name         string
	Description  string
	Aliases      []string
	AdminCreated bool
}

// member is one entry of a group's member list: never more than its ID, email, kind, role and status.
type member struct {
	ID     string
	Email  string
	Type   string
	Role   string
	Status string
}

// listed says whether a member user counts: a suspended or archived user keeps its memberships but signs in nowhere.
func (m *member) listed() bool {
	return m.Type == "USER" && m.Status != "SUSPENDED" && m.Status != "ARCHIVED"
}

// discoveryScopes are the scopes a run needs.
func discoveryScopes(config *Config) []string {
	scopes := []string{scopeGroupRead}
	if config.IncludeMembers {
		scopes = append(scopes, scopeUserRead)
	}
	if config.IncludeOrgUnits {
		scopes = append(scopes, scopeOrgUnitRead)
	}
	if config.IncludeSharedDrives {
		scopes = append(scopes, scopeDriveRead)
	}
	return scopes
}

func listGroups(ctx context.Context, svc *services, customer string) ([]group, error) {
	var out []group
	err := listPages("listing Google groups", func(token string) (string, error) {
		call := svc.dir.Groups.List().Context(ctx).Customer(customer).MaxResults(pageSize).Fields(groupFields)
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, g := range page.Groups {
			if g == nil {
				continue
			}
			out = append(out, group{ID: g.Id, Email: g.Email, Name: g.Name, Description: g.Description, Aliases: g.Aliases, AdminCreated: g.AdminCreated})
		}
		return page.NextPageToken, nil
	})
	return out, err
}

// listMembers reads a group's direct members.
func listMembers(ctx context.Context, svc *services, groupKey string) ([]member, error) {
	var out []member
	err := listPages("listing the members of Google group "+groupKey, func(token string) (string, error) {
		call := svc.dir.Members.List(groupKey).Context(ctx).MaxResults(pageSize).Fields(memberFields)
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, m := range page.Members {
			if m == nil {
				continue
			}
			out = append(out, member{ID: m.Id, Email: m.Email, Type: m.Type, Role: m.Role, Status: m.Status})
		}
		return page.NextPageToken, nil
	})
	return out, err
}

// userNames looks up member users' display names, reading only what everyone in the domain can see of a user (viewType domain_public) and only the name and email, once per user per run.
type userNames struct {
	svc   *services
	names map[string]string
	found map[string]bool
}

func newUserNames(svc *services) *userNames {
	return &userNames{svc: svc, names: map[string]string{}, found: map[string]bool{}}
}

// lookup returns a user's display name and whether the user is in the directory: an address outside the account, such as an external member's, is not.
func (u *userNames) lookup(ctx context.Context, email string) (string, bool, error) {
	key := strings.ToLower(email)
	if found, ok := u.found[key]; ok {
		return u.names[key], found, nil
	}
	user, err := u.svc.dir.Users.Get(email).Context(ctx).ViewType("domain_public").Fields(userFields).Do()
	if statusOf(err) == http.StatusNotFound {
		u.found[key] = false
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the name of Google user %s: %w", email, err)
	}
	name := ""
	if user.Name != nil {
		name = oneLine(user.Name.FullName)
	}
	u.found[key], u.names[key] = true, name
	return name, true, nil
}

func listOrgUnits(ctx context.Context, svc *services, customer string) ([]*admin.OrgUnit, error) {
	page, err := svc.dir.Orgunits.List(customer).Context(ctx).Type("all").Fields(orgUnitFields).Do()
	if err != nil {
		return nil, fmt.Errorf("listing organisational units: %w", err)
	}
	return page.OrganizationUnits, nil
}

// sharedDrive is what is catalogued of a shared drive.
type sharedDrive struct {
	ID           string
	Name         string
	Created      string
	Hidden       bool
	Restrictions []string
}

func listDrives(ctx context.Context, svc *services) ([]sharedDrive, error) {
	var out []sharedDrive
	err := listPages("listing shared drives", func(token string) (string, error) {
		call := svc.drive.Drives.List().Context(ctx).UseDomainAdminAccess(true).PageSize(drivePageSize).Fields(driveListFields)
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, d := range page.Drives {
			if d == nil {
				continue
			}
			out = append(out, sharedDrive{ID: d.Id, Name: d.Name, Created: d.CreatedTime, Hidden: d.Hidden, Restrictions: restrictionNames(d.Restrictions)})
		}
		return page.NextPageToken, nil
	})
	return out, err
}

// restrictionNames lists the restrictions turned on for a drive.
func restrictionNames(r *drive.DriveRestrictions) []string {
	if r == nil {
		return nil
	}
	var out []string
	for name, on := range map[string]bool{
		"admin_managed_restrictions":                    r.AdminManagedRestrictions,
		"copy_requires_writer_permission":               r.CopyRequiresWriterPermission,
		"domain_users_only":                             r.DomainUsersOnly,
		"drive_members_only":                            r.DriveMembersOnly,
		"sharing_folders_requires_organizer_permission": r.SharingFoldersRequiresOrganizerPermission,
		"download_restricted_for_readers":               r.DownloadRestriction != nil && r.DownloadRestriction.RestrictedForReaders,
		"download_restricted_for_writers":               r.DownloadRestriction != nil && r.DownloadRestriction.RestrictedForWriters,
	} {
		if on {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// groupGrant is one group's access to a shared drive.
type groupGrant struct {
	Email string
	Role  string
}

// listDriveGroups reads a shared drive's permissions and keeps only those given to groups: a person's own access is dropped as it is read.
func listDriveGroups(ctx context.Context, svc *services, driveID string) ([]groupGrant, error) {
	var out []groupGrant
	err := listPages("listing the permissions of shared drive "+driveID, func(token string) (string, error) {
		call := svc.drive.Permissions.List(driveID).Context(ctx).SupportsAllDrives(true).UseDomainAdminAccess(true).PageSize(drivePageSize).Fields(permissionFields)
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, p := range page.Permissions {
			if p == nil || p.Type != "group" || p.Deleted || p.EmailAddress == "" {
				continue
			}
			out = append(out, groupGrant{Email: p.EmailAddress, Role: p.Role})
		}
		return page.NextPageToken, nil
	})
	return out, err
}

// listTopFolders reads the folders at the top of a shared drive. Google lists a shared drive's files only to its members, so a drive the admin is not a member of answers 404 and has none to report.
func listTopFolders(ctx context.Context, svc *services, driveID string) ([]*drive.File, error) {
	var out []*drive.File
	q := "'" + driveID + "' in parents and mimeType = '" + folderMimeType + "' and trashed = false"
	err := listPages("listing the folders of shared drive "+driveID, func(token string) (string, error) {
		call := svc.drive.Files.List().Context(ctx).Corpora("drive").DriveId(driveID).IncludeItemsFromAllDrives(true).SupportsAllDrives(true).
			Q(q).PageSize(1000).Fields(googleapi.Field(folderFields))
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, f := range page.Files {
			if f != nil {
				out = append(out, f)
			}
		}
		return page.NextPageToken, nil
	})
	if statusOf(err) == http.StatusNotFound {
		return nil, nil
	}
	return out, err
}

// Discover catalogues the account. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	svc, err := s.connect(ctx, config, discoveryScopes(config), userAgent)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)

	groups, err := listGroups(ctx, svc, config.Customer)
	if err != nil {
		return nil, err
	}
	var kept []group
	for _, g := range groups {
		if config.Filter != nil && !pluginsdk.ShouldIncludeResource(g.Email, *config.Filter) {
			continue
		}
		if !idPattern.MatchString(g.ID) || g.Email == "" {
			return nil, fmt.Errorf("listing Google groups: %q is not a Google group", g.ID)
		}
		kept = append(kept, g)
		b.groupMRN[g.ID] = config.AssetMRN(groupType, provider, g.ID)
		b.groupByEmail[strings.ToLower(g.Email)] = g.ID
	}

	names := newUserNames(svc)
	for i := range kept {
		g := &kept[i]
		members, err := listMembers(ctx, svc, g.ID)
		if err != nil {
			return nil, err
		}
		var people []string
		truncated := false
		if config.IncludeMembers {
			if people, truncated, err = memberLines(ctx, names, members, config.MaxMembers); err != nil {
				return nil, err
			}
		}
		b.addGroup(g, members, people, truncated)
	}

	if config.IncludeOrgUnits {
		units, err := listOrgUnits(ctx, svc, config.Customer)
		if err != nil {
			return nil, err
		}
		if err := b.addOrgUnits(units); err != nil {
			return nil, err
		}
	}

	if config.IncludeSharedDrives {
		drives, err := listDrives(ctx, svc)
		if err != nil {
			return nil, err
		}
		for i := range drives {
			d := &drives[i]
			if config.Filter != nil && !pluginsdk.ShouldIncludeResource(d.Name, *config.Filter) {
				continue
			}
			if !idPattern.MatchString(d.ID) {
				return nil, fmt.Errorf("listing shared drives: %q is not a shared drive ID", d.ID)
			}
			grants, err := listDriveGroups(ctx, svc, d.ID)
			if err != nil {
				return nil, err
			}
			driveMRN := b.addDrive(d, grants)
			if !config.IncludeDriveFolders {
				continue
			}
			folders, err := listTopFolders(ctx, svc, d.ID)
			if err != nil {
				return nil, err
			}
			for _, f := range folders {
				if idPattern.MatchString(f.Id) {
					b.addFolder(d, driveMRN, f)
				}
			}
		}
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Google Workspace discovery completed")
	return b.result, nil
}

// memberLines records up to limit member users of the directory, sorted by email, as "Display Name <work email>". External members, which are not users of the account, are left out.
func memberLines(ctx context.Context, names *userNames, members []member, limit int) ([]string, bool, error) {
	var emails []string
	for i := range members {
		if members[i].listed() && members[i].Email != "" {
			emails = append(emails, strings.ToLower(oneLine(members[i].Email)))
		}
	}
	slices.Sort(emails)
	emails = slices.Compact(emails)
	var out []string
	for _, email := range emails {
		if len(out) == limit {
			return out, true, nil
		}
		name, found, err := names.lookup(ctx, email)
		if err != nil {
			return nil, false, err
		}
		if !found {
			continue
		}
		if name == "" {
			out = append(out, email)
		} else {
			out = append(out, name+" <"+email+">")
		}
	}
	return out, false, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config       *Config
	result       *pluginsdk.DiscoveryResult
	groupMRN     map[string]string
	groupByEmail map[string]string
	edges        map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:       config,
		result:       &pluginsdk.DiscoveryResult{},
		groupMRN:     map[string]string{},
		groupByEmail: map[string]string{},
		edges:        map[string]bool{},
	}
}

func (b *builder) addGroup(g *group, members []member, people []string, truncated bool) {
	mrn := b.groupMRN[g.ID]
	email := oneLine(g.Email)
	metadata := map[string]any{
		"group_id":      g.ID,
		"email":         email,
		"admin_created": g.AdminCreated,
		"url":           adminConsole + "/groups/" + g.ID,
	}
	putIf(metadata, "display_name", oneLine(g.Name))
	var aliases []string
	for _, a := range g.Aliases {
		if a = oneLine(a); a != "" {
			aliases = append(aliases, a)
		}
	}
	slices.Sort(aliases)
	putList(metadata, "aliases", aliases)
	if b.config.IncludeMembers {
		putList(metadata, "members", people)
		if truncated {
			metadata["members_truncated"] = true
		}
	}
	b.add(groupType, email, mrn, g.Description, metadata["url"].(string), metadata)
	// A nested group's members are members of this one, so it feeds this group, as Okta's rule-fed groups do.
	for i := range members {
		m := &members[i]
		if m.Type != "GROUP" {
			continue
		}
		child := m.ID
		if _, ok := b.groupMRN[child]; !ok {
			child = b.groupByEmail[strings.ToLower(m.Email)]
		}
		b.edge(b.groupMRN[child], mrn, "FEEDS")
	}
}

// addOrgUnits catalogues the unit tree. The top-level unit is never listed by Google, so it is catalogued as / from the parent its children name.
func (b *builder) addOrgUnits(units []*admin.OrgUnit) error {
	unitID := func(raw string) string { return strings.TrimPrefix(raw, "id:") }
	mrnOf := map[string]string{}
	for _, u := range units {
		if u == nil {
			continue
		}
		id := unitID(u.OrgUnitId)
		if !idPattern.MatchString(id) {
			return fmt.Errorf("listing organisational units: %q is not an organisational unit ID", u.OrgUnitId)
		}
		mrnOf[id] = b.config.AssetMRN(orgUnitType, provider, id)
	}
	slices.SortFunc(units, func(x, y *admin.OrgUnit) int { return strings.Compare(x.OrgUnitPath, y.OrgUnitPath) })
	rootAdded := false
	for _, u := range units {
		if u == nil {
			continue
		}
		id := unitID(u.OrgUnitId)
		parent := unitID(u.ParentOrgUnitId)
		if u.ParentOrgUnitPath == "/" && idPattern.MatchString(parent) && !rootAdded {
			rootAdded = true
			mrnOf[parent] = b.config.AssetMRN(orgUnitType, provider, parent)
			b.add(orgUnitType, "/", mrnOf[parent], "", "", map[string]any{"org_unit_id": parent, "path": "/"})
		}
		metadata := map[string]any{"org_unit_id": id}
		putIf(metadata, "path", oneLine(u.OrgUnitPath))
		putIf(metadata, "parent_path", oneLine(u.ParentOrgUnitPath))
		b.add(orgUnitType, oneLine(u.OrgUnitPath), mrnOf[id], u.Description, "", metadata)
		b.edge(mrnOf[parent], mrnOf[id], "CONTAINS")
	}
	return nil
}

func (b *builder) addDrive(d *sharedDrive, grants []groupGrant) string {
	mrn := b.config.AssetMRN(driveType, provider, d.ID)
	link := "https://drive.google.com/drive/folders/" + d.ID
	metadata := map[string]any{"drive_id": d.ID, "hidden": d.Hidden, "url": link}
	putIf(metadata, "created", d.Created)
	putList(metadata, "restrictions", d.Restrictions)
	var access []string
	var sources []string
	for _, gr := range grants {
		email := strings.ToLower(oneLine(gr.Email))
		line := email
		if role := oneLine(gr.Role); role != "" {
			line += " (" + role + ")"
		}
		if !slices.Contains(access, line) {
			access = append(access, line)
		}
		if id, ok := b.groupByEmail[email]; ok {
			sources = append(sources, id)
		}
	}
	slices.Sort(access)
	putList(metadata, "group_access", access)
	b.add(driveType, oneLine(d.Name), mrn, "", link, metadata)
	slices.Sort(sources)
	for _, id := range sources {
		b.edge(b.groupMRN[id], mrn, "DEPENDS_ON")
	}
	return mrn
}

func (b *builder) addFolder(d *sharedDrive, driveMRN string, f *drive.File) {
	mrn := b.config.AssetMRN(folderType, provider, f.Id)
	link := "https://drive.google.com/drive/folders/" + f.Id
	metadata := map[string]any{"folder_id": f.Id, "drive_id": d.ID, "url": link}
	b.add(folderType, oneLine(d.Name)+"/"+oneLine(f.Name), mrn, "", link, metadata)
	b.edge(driveMRN, mrn, "CONTAINS")
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == "" || target == "" || source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Google Workspace", Icon: "googleworkspace", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}
