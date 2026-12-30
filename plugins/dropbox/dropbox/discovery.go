package dropbox

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. A shared folder is open to its members alone, however few they are, so only the texts in one shared with the whole team get it, or every text when the pipeline says include_limited.
	openStatistic = "marmot.text.open"
	// closedReason is the metadata field that says why a text isn't marked.
	closedReason = "text_closed_reason"
	closedText   = "Dropbox does not say that the whole team may see the document. Use an account that sees only what everyone may and turn on include_limited."
)

// maxListEntries bounds one folder's recursive listing. A listing past it fails the run rather than catalogue an arbitrary part of the folder.
const maxListEntries = 500000

// discovery reads what the config names and turns it into assets, edges, statistics and documentation.
//
// Edges: a folder CONTAINS each folder and document directly in it. A folder named in the config, or a shared folder catalogued as a root, has no parent edge unless another root contains it.
type discovery struct {
	config *Config
	client *client
	now    time.Time

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	docs    []pluginsdk.Documentation
	stats   []pluginsdk.Statistic

	// shared maps a shared folder ID to what Dropbox says of the folder.
	shared map[string]*sharedFolder
	// access holds who the shared folders asked about are shared with, by their IDs, and nil for one that Dropbox doesn't tell of.
	access map[string]*folderAccess
	// links maps a file ID or lower-case path to a public shared link.
	links map[string]string
	// restricted holds the shared folders left out with everything in them, since only some of the people in the folder around them may see them. It maps their IDs to their paths.
	restricted map[string]string
	// left holds the listed folders and files that are left out for it.
	left []leftOut
	// openInside holds the MRNs of the folders in one that is left out which the pipeline names, so they are read by themselves.
	openInside []string
	// unplaced holds the MRNs of the shared folders found while Dropbox listed no shared folder at all.
	unplaced []string
	// seen holds the IDs of the folders and files already catalogued, so overlapping folders are read once.
	seen      map[string]bool
	items     int
	truncated bool
}

func newDiscovery(config *Config, c *client) *discovery {
	return &discovery{config: config, client: c, now: time.Now(), shared: map[string]*sharedFolder{}, access: map[string]*folderAccess{}, links: map[string]string{}, seen: map[string]bool{}, restricted: map[string]string{}}
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	return &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.lineage, Documentation: d.docs, Statistics: d.stats}
}

func (d *discovery) run(ctx context.Context) error {
	if d.config.TeamSpace {
		if err := d.client.usePathRoot(ctx); err != nil {
			return err
		}
	}
	roots := make([]string, 0, len(d.config.Folders))
	for _, f := range d.config.Folders {
		roots = append(roots, normalisePath(f))
	}
	sharedRoots, err := d.readShared(ctx, roots)
	if err != nil {
		return err
	}
	sharedRoots = slices.DeleteFunc(sharedRoots, d.inRestricted)
	if len(d.restricted) > 0 {
		log.Info().Int("folders", len(d.restricted)).Msg("Left out folders with members of their own that the pipeline does not name")
	}
	sort.Strings(sharedRoots)
	roots = append(roots, sharedRoots...)

	if d.config.IncludeFiles {
		if d.links, err = publicLinks(ctx, d.client); err != nil {
			return err
		}
	}
	for _, root := range roots {
		if d.truncated {
			break
		}
		if err := d.walk(ctx, root); err != nil {
			return err
		}
	}
	if d.truncated {
		log.Warn().Int("max_items", d.config.MaxItems).Msg("Stopped cataloguing folders and documents at max_items; raise it to catalog the rest")
	}
	return nil
}

// readShared reads the shared folders and which of them are left out, since roots names none of those, and returns the paths of the ones to catalogue.
func (d *discovery) readShared(ctx context.Context, roots []string) ([]string, error) {
	folders, err := listSharedFolders(ctx, d.client)
	if err != nil {
		return nil, fmt.Errorf("reading shared folders: %w", err)
	}
	var sharedRoots []string
	for i := range folders {
		f := &folders[i]
		if !namespacePattern.MatchString(f.SharedFolderID) {
			continue
		}
		d.shared[f.SharedFolderID] = f
		named := slices.ContainsFunc(roots, func(r string) bool { return f.PathLower != "" && strings.ToLower(r) == f.PathLower })
		if f.restricted() && !named {
			d.restricted[f.SharedFolderID] = f.PathLower
			// The run may stop at max_items before it lists the folder.
			if fileIDPattern.MatchString(f.FolderID) {
				d.left = append(d.left, leftOut{d.mrnOf("folder", f.FolderID), folderType, provider})
			}
		}
		// An unmounted shared folder has no path, so it cannot be listed.
		if d.config.IncludeSharedFolders && f.PathLower != "" {
			sharedRoots = append(sharedRoots, f.PathLower)
		}
	}
	return sharedRoots, nil
}

// inRestricted reports whether a path is a folder that is left out or is in one.
func (d *discovery) inRestricted(p string) bool {
	for _, r := range d.restricted {
		if r != "" && (p == r || strings.HasPrefix(p, r+"/")) {
			return true
		}
	}
	return false
}

func (d *discovery) edge(source, target string) {
	if source != "" && target != "" && source != target {
		d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: "CONTAINS"})
	}
}

// mrnName turns a Dropbox ID into the name part of an MRN. MRN names are lower-cased, and Dropbox IDs are base64url and so tell case apart, so the ID's bytes are written as hex: a4ayc_80_OEAAAAAAAAAXw becomes 6b86b273ff34fce1000000000000005f. An ID that is not base64url is written as x and the hex of its text.
func mrnName(id string) string {
	raw := strings.TrimPrefix(id, "id:")
	if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil && len(b) > 0 {
		return hex.EncodeToString(b)
	}
	return "x" + hex.EncodeToString([]byte(raw))
}

func (d *discovery) mrnOf(kind, id string) string {
	name := mrnName(id)
	if kind == "folder" {
		return d.config.AssetMRN(folderType, provider, name)
	}
	return d.config.AssetMRN(fileType, provider, name)
}

// walk catalogues a folder and everything under it, parents before children, up to max_items. A folder that cannot be listed fails the run.
func (d *discovery) walk(ctx context.Context, root string) error {
	rootLower := strings.ToLower(root)
	rootMRN := ""
	if root != "" {
		r, err := getMetadata(ctx, d.client, root)
		if err != nil {
			return fmt.Errorf("reading folder %s: %w", root, err)
		}
		if r.Tag != "folder" || !fileIDPattern.MatchString(r.ID) {
			return fmt.Errorf("%s is not a folder", root)
		}
		if d.seen[r.ID] {
			// Already listed under another root.
			return nil
		}
		if r.PathLower != "" {
			rootLower = r.PathLower
		}
		if d.items >= d.config.MaxItems {
			d.truncated = true
			return nil
		}
		d.items++
		d.seen[r.ID] = true
		rootMRN = d.mrnOf("folder", r.ID)
		if err := d.addFolder(ctx, r); err != nil {
			return err
		}
	}
	entries, err := listFolder(ctx, d.client, root, maxListEntries)
	if err != nil {
		return fmt.Errorf("listing folder %s: %w", displayRoot(root), err)
	}
	// Parents before children, so each entry's folder is known when it is reached.
	sort.SliceStable(entries, func(i, j int) bool {
		di, dj := strings.Count(entries[i].PathLower, "/"), strings.Count(entries[j].PathLower, "/")
		if di != dj {
			return di < dj
		}
		return entries[i].PathLower < entries[j].PathLower
	})
	entries = d.withoutRestricted(entries, rootLower)
	parents := map[string]string{rootLower: rootMRN}
	if rootLower == "" {
		parents["/"] = ""
	}
	for i := range entries {
		e := &entries[i]
		if e.PathLower == "" || e.PathLower == rootLower || (e.Tag != "folder" && e.Tag != "file") {
			continue
		}
		parentMRN, ok := parents[path.Dir(e.PathLower)]
		if !ok {
			// Its folder was not catalogued: it lies past max_items.
			continue
		}
		if e.Tag == "file" && !d.wantFile(e) {
			continue
		}
		if !fileIDPattern.MatchString(e.ID) {
			return fmt.Errorf("Dropbox returned the ID %q, which is not one", e.ID)
		}
		mrn := d.mrnOf(e.Tag, e.ID)
		if d.seen[e.ID] {
			// Reached again through an overlapping root: the edge is kept, the item is not read twice.
			d.edge(parentMRN, mrn)
			if e.Tag == "folder" {
				parents[e.PathLower] = mrn
			}
			continue
		}
		if d.items >= d.config.MaxItems {
			d.truncated = true
			return nil
		}
		d.items++
		d.seen[e.ID] = true
		if e.Tag == "folder" {
			if err := d.addFolder(ctx, e); err != nil {
				return err
			}
			parents[e.PathLower] = mrn
		} else if err := d.addFile(ctx, e); err != nil {
			return err
		}
		d.edge(parentMRN, mrn)
	}
	return nil
}

// leavesOut reports whether a folder is left out for who may see it.
func (d *discovery) leavesOut(e *entry) bool {
	id := e.sharedFolderID()
	_, restricted := d.restricted[id]
	// Of a shared folder that the list of them does not hold, nothing is known of who may see it.
	return restricted || id != "" && d.shared[id] == nil || e.closed()
}

// withoutRestricted drops the folders that are left out and everything in them from a listing that has parents before children.
func (d *discovery) withoutRestricted(entries []entry, root string) []entry {
	closed, unread := map[string]bool{}, map[string]bool{}
	return slices.DeleteFunc(entries, func(e entry) bool {
		if e.PathLower == "" || e.PathLower == root {
			return false
		}
		if !closed[path.Dir(e.PathLower)] && (e.Tag != "folder" || !d.leavesOut(&e)) {
			return false
		}
		if e.Tag == "folder" {
			closed[e.PathLower] = true
		}
		if named := d.namedAbove(e.PathLower, root); named != "" {
			if named == e.PathLower && e.Tag == "folder" && fileIDPattern.MatchString(e.ID) {
				d.openInside = append(d.openInside, d.mrnOf("folder", e.ID))
			}
			return true
		}
		// An empty list of shared folders doesn't tell which are closed.
		if unread[path.Dir(e.PathLower)] || e.Tag == "folder" && len(d.shared) == 0 && !e.closed() && !closed[path.Dir(e.PathLower)] {
			if e.Tag == "folder" {
				unread[e.PathLower] = true
				if fileIDPattern.MatchString(e.ID) {
					d.unplaced = append(d.unplaced, d.mrnOf("folder", e.ID))
				}
			}
			return true
		}
		if (e.Tag == "folder" || e.Tag == "file" && d.wantFile(&e)) && fileIDPattern.MatchString(e.ID) {
			assetType := folderType
			if e.Tag == "file" {
				assetType = fileType
			}
			d.left = append(d.left, leftOut{d.mrnOf(e.Tag, e.ID), assetType, provider})
		}
		return true
	})
}

// namedAbove returns the folder the pipeline names that a path is or is in, below the root being read, or "".
func (d *discovery) namedAbove(p, root string) string {
	for _, f := range d.config.Folders {
		if f = strings.ToLower(normalisePath(f)); (p == f || strings.HasPrefix(p, f+"/")) && len(f) > len(root) {
			return f
		}
	}
	return ""
}

func displayRoot(root string) string {
	if root == "" {
		return "/"
	}
	return root
}

func (d *discovery) wantFile(e *entry) bool {
	return d.config.IncludeFiles && slices.Contains(d.config.Extensions, e.extension())
}

func (d *discovery) addFolder(ctx context.Context, e *entry) error {
	mrn := d.mrnOf("folder", e.ID)
	metadata := map[string]any{}
	putIf(metadata, "folder_id", e.ID)
	putIf(metadata, "path", oneLine(e.PathDisplay))
	if id := e.sharedFolderID(); id != "" {
		metadata["shared"] = true
		metadata["shared_folder_id"] = id
		if sf := d.shared[id]; sf != nil {
			putIf(metadata, "team_folder", sf.IsTeamFolder)
			var owners []string
			for _, o := range sf.OwnerDisplayNames {
				if o = oneLine(o); o != "" {
					owners = append(owners, o)
				}
			}
			slices.Sort(owners)
			putIf(metadata, "owners", slices.Compact(owners))
		}
		if d.config.IncludeMembers {
			who, err := folderMembers(ctx, d.client, id)
			if err != nil {
				return err
			}
			d.access[id] = who
			putIf(metadata, "members", who.users)
			putIf(metadata, "groups", who.groups)
		}
	}
	link := webURL("folder", e.PathDisplay)
	putIf(metadata, "url", link)
	d.assets = append(d.assets, d.asset(folderType, mrn, oneLine(e.Name), link, metadata))
	return nil
}

func (d *discovery) addFile(ctx context.Context, e *entry) error {
	mrn := d.mrnOf("file", e.ID)
	metadata := map[string]any{}
	putIf(metadata, "file_id", e.ID)
	putIf(metadata, "path", oneLine(e.PathDisplay))
	putIf(metadata, "extension", e.extension())
	putIf(metadata, "modified", e.ServerModified)
	putIf(metadata, "content_hash", e.ContentHash)
	if l := d.links[e.ID]; l != "" {
		metadata["public_link"] = l
	} else if l := d.links[e.PathLower]; l != "" {
		metadata["public_link"] = l
	}
	link := webURL("file", e.PathDisplay)
	putIf(metadata, "url", link)
	d.assets = append(d.assets, d.asset(fileType, mrn, oneLine(e.Name), link, metadata))
	d.stats = append(d.stats, pluginsdk.Statistic{AssetMRN: mrn, MetricName: "asset.size_bytes", Value: float64(e.Size)})

	if d.config.IncludeText && canReadText(e) {
		text, _, err := readText(ctx, d.client, e, maxTextBytes)
		if err != nil {
			return err
		}
		if text != "" {
			d.docs = append(d.docs, pluginsdk.Documentation{MRN: mrn, Content: text, Source: provider})
			open, err := d.open(ctx, e)
			if err != nil {
				return err
			}
			if open {
				d.stats = append(d.stats, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
			} else {
				metadata[closedReason] = closedText
			}
		}
	}
	return nil
}

// open reports whether everybody may read a document: the shared folder it is in, or one whose members that folder has too, is shared with the whole team. Dropbox is asked once for each shared folder.
func (d *discovery) open(ctx context.Context, e *entry) (bool, error) {
	if d.config.IncludeLimited {
		return true, nil
	}
	if e.SharingInfo == nil || e.closed() {
		return false, nil
	}
	seen := map[string]bool{}
	for id := e.SharingInfo.ParentSharedFolderID; namespacePattern.MatchString(id) && !seen[id]; {
		seen[id] = true
		folder := d.shared[id]
		if folder == nil {
			return false, nil
		}
		who, asked := d.access[id]
		if !asked {
			var err error
			if who, err = folderMembers(ctx, d.client, id); err != nil {
				// A refusal closes the texts of this folder, and an outage fails the run as any other request does.
				if s := statusOf(err); s != http.StatusForbidden && s != http.StatusConflict {
					return false, err
				}
				log.Warn().Err(err).Str("shared_folder", id).Msg("Dropbox does not say who a shared folder is shared with, so its texts stay closed")
				who = nil
			}
			d.access[id] = who
		}
		if who != nil && who.wholeTeam {
			return true, nil
		}
		if folder.restricted() {
			return false, nil
		}
		id = folder.ParentSharedFolderID
	}
	return false, nil
}

// asset builds one asset with the pipeline's tags and external links.
func (d *discovery) asset(assetType, mrn, name, link string, metadata map[string]any) pluginsdk.Asset {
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
	if strings.HasPrefix(link, "https://") {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: "Open in Dropbox", Icon: "mdi:open-in-new", URL: link})
	}
	for _, l := range d.config.ExternalLinks {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: l.Name, Icon: l.Icon, URL: l.URL})
	}
	return asset
}
