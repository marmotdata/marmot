package guru

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The shapes below follow Guru's published API reference (developer.getguru.com/reference): CollectionModel, Folder, FolderItem (FolderCard and SubFolder), Card, User, CardVerifier (UserVerifier and UserGroupVerifier) and Tag. Only the fields the plugin uses are decoded, so a person's email, a collection's token, comments, analytics and collaborators never leave the response.

// person is a Guru user, by name only: the API also sends their email address, which is never decoded.
type person struct {
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
}

func (p *person) name() string {
	if p == nil {
		return ""
	}
	return oneLine(p.FirstName + " " + p.LastName)
}

type verifier struct {
	Type      string  `json:"type"`
	User      *person `json:"user"`
	UserGroup *struct {
		Name string `json:"name"`
	} `json:"userGroup"`
}

func (v verifier) name() string {
	switch {
	case v.User != nil:
		return v.User.name()
	case v.UserGroup != nil:
		return oneLine(v.UserGroup.Name)
	}
	return ""
}

type collectionRef struct {
	ID string `json:"id"`
}

type collection struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	Description          string `json:"description"`
	CollectionType       string `json:"collectionType"`
	SyncType             string `json:"syncType"`
	PublicCardsEnabled   bool   `json:"publicCardsEnabled"`
	Deleted              bool   `json:"deleted"`
	Cards                *int64 `json:"cards"`
	VerificationInterval int    `json:"defaultVerificationInterval"`
	DateCreated          string `json:"dateCreated"`
	Slug                 string `json:"slug"`
}

type folder struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Description   string         `json:"description"`
	Slug          string         `json:"slug"`
	LastModified  string         `json:"lastModified"`
	Home          bool           `json:"home"`
	Collection    *collectionRef `json:"collection"`
	NumberOfFacts *int64         `json:"numberOfFacts"`
}

type card struct {
	ID                   string                   `json:"id"`
	Title                string                   `json:"preferredPhrase"`
	Content              string                   `json:"content"`
	Slug                 string                   `json:"slug"`
	Collection           *collectionRef           `json:"collection"`
	Tags                 []struct{ Value string } `json:"tags"`
	VerificationState    string                   `json:"verificationState"`
	VerificationReason   string                   `json:"verificationReason"`
	VerificationType     string                   `json:"verificationType"`
	VerificationInterval int                      `json:"verificationInterval"`
	LastVerified         string                   `json:"lastVerified"`
	LastVerifiedBy       *person                  `json:"lastVerifiedBy"`
	NextVerification     string                   `json:"nextVerificationDate"`
	Verifiers            []verifier               `json:"verifiers"`
	Owner                *person                  `json:"owner"`
	ShareStatus          string                   `json:"shareStatus"`
	DateCreated          string                   `json:"dateCreated"`
	LastModified         string                   `json:"lastModified"`
	Version              int64                    `json:"version"`
	Archived             bool                     `json:"archived"`
}

// folderItem is one entry of a folder: a card or a subfolder, told apart by type.
type folderItem struct {
	card
	Type         string `json:"type"`
	FolderTitle  string `json:"title"`
	Description  string `json:"description"`
	Home         bool   `json:"home"`
	FolderNumber *int64 `json:"numberOfFacts"`
}

// catalogCard is one card the run catalogues, with every catalogued folder it sits in.
type catalogCard struct {
	card    card
	coll    string
	folders []string
}

type catalogFolder struct {
	folder folder
	coll   string
	parent string
}

// reader holds what one run read.
type reader struct {
	config      *Config
	client      *client
	collections []collection
	folders     []*catalogFolder
	folderByID  map[string]*catalogFolder
	// homes holds each collection's home folder, which stands for the collection itself.
	homes     map[string]string
	cards     []*catalogCard
	cardByID  map[string]*catalogCard
	collected map[string]bool
	full      bool
	// private holds the cards left out because only some people may see them.
	private map[string]bool
	// limited holds the collections left out because only some people may see them.
	limited []string
	limits  *limits
}

// shared reports whether everyone who can read the collection may read the card.
func (c *card) shared() bool { return sharedStatus(c.ShareStatus) }

func sharedStatus(s string) bool { return s == "TEAM" || s == "PUBLIC" }

func (r *reader) read(ctx context.Context) error {
	r.folderByID = map[string]*catalogFolder{}
	r.homes = map[string]string{}
	r.cardByID = map[string]*catalogCard{}
	r.collected = map[string]bool{}
	r.private = map[string]bool{}
	cols, err := list[collection](ctx, r.client, "/collections", nil)
	if err != nil {
		return fmt.Errorf("listing collections: %w", err)
	}
	for _, c := range cols {
		if c.Deleted || !idPattern.MatchString(c.ID) {
			continue
		}
		if len(r.config.Collections) > 0 && !slices.Contains(r.config.Collections, c.ID) {
			continue
		}
		r.collections = append(r.collections, c)
		r.collected[c.ID] = true
	}
	for _, id := range r.config.Collections {
		if !r.collected[id] {
			return fmt.Errorf("collection %s is not one the token can read", id)
		}
	}
	if err := r.leaveOut(ctx); err != nil {
		return err
	}
	for _, c := range r.collections {
		if err := r.readCollection(ctx, &c); err != nil {
			return err
		}
	}
	return r.readUnfiled(ctx)
}

// leaveOut drops the collections that only some may see before anything in them is read.
func (r *reader) leaveOut(ctx context.Context) error {
	r.limits = &limits{client: r.client, off: r.config.IncludeLimited}
	var kept []collection
	untold := 0
	for _, c := range r.collections {
		hidden, err := r.limits.limited(ctx, c.ID)
		if err != nil {
			return err
		}
		if hidden {
			delete(r.collected, c.ID)
			r.limited = append(r.limited, c.ID)
			continue
		}
		if !r.limits.tells(c.ID) {
			untold++
		}
		kept = append(kept, c)
	}
	if untold > 0 {
		log.Warn().Int("collections", untold).Msg("Guru does not tell this token who may see some collections, so search and assistants leave the texts of their cards closed. The metadata of each card says what opens it")
	}
	r.collections = kept
	return nil
}

// readCollection lists a collection's folders and then each folder's subfolders and cards.
func (r *reader) readCollection(ctx context.Context, c *collection) error {
	folders, err := list[folder](ctx, r.client, "/folders", url.Values{"collection": {c.ID}})
	if err != nil {
		return fmt.Errorf("listing the folders of %s: %w", oneLine(c.Name), err)
	}
	var queue []string
	for _, f := range folders {
		if !idPattern.MatchString(f.ID) || (f.Collection != nil && f.Collection.ID != "" && f.Collection.ID != c.ID) {
			continue
		}
		if f.Home {
			r.homes[c.ID] = f.ID
		}
		if r.folderByID[f.ID] == nil {
			r.addFolder(f, c.ID)
			queue = append(queue, f.ID)
		}
	}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		items, err := list[folderItem](ctx, r.client, "/folders/"+pathID(id)+"/items", url.Values{"cardDetail": {"FULL"}})
		if err != nil {
			return fmt.Errorf("listing the items of folder %s in %s: %w", oneLine(r.folderByID[id].folder.Title), oneLine(c.Name), err)
		}
		for _, it := range items {
			if !idPattern.MatchString(it.ID) {
				continue
			}
			switch it.Type {
			case "folder":
				sub := r.folderByID[it.ID]
				if sub == nil {
					sub = r.addFolder(folder{ID: it.ID, Title: it.FolderTitle, Description: it.Description, Slug: it.Slug, LastModified: it.LastModified, Home: it.Home, NumberOfFacts: it.FolderNumber}, c.ID)
					queue = append(queue, it.ID)
				}
				if sub.parent == "" && it.ID != id {
					sub.parent = id
				}
			case "card":
				r.addCard(it.card, c.ID, id)
			}
		}
	}
	return nil
}

func (r *reader) addFolder(f folder, coll string) *catalogFolder {
	cf := &catalogFolder{folder: f, coll: coll}
	r.folderByID[f.ID] = cf
	r.folders = append(r.folders, cf)
	return cf
}

// addCard records a card the first time it is seen and each folder it is seen in. Archived and private cards are left out; drafts are never listed by these endpoints.
func (r *reader) addCard(c card, coll, folderID string) {
	if c.Archived || !idPattern.MatchString(c.ID) {
		return
	}
	if !c.shared() {
		r.private[c.ID] = true
		return
	}
	cc := r.cardByID[c.ID]
	if cc == nil {
		if len(r.cards) >= r.config.MaxCards {
			if !r.full {
				log.Warn().Int("max_cards", r.config.MaxCards).Msg("Reached max_cards; the remaining cards are not catalogued")
				r.full = true
			}
			return
		}
		cc = &catalogCard{card: c, coll: coll}
		r.cardByID[c.ID] = cc
		r.cards = append(r.cards, cc)
	}
	if folderID != "" && !slices.Contains(cc.folders, folderID) {
		cc.folders = append(cc.folders, folderID)
	}
}

// readUnfiled finds the cards of the catalogued collections that sit in no folder, with Guru Query Language's boardCount, which counts folders. Cards of other collections are dropped as they arrive.
func (r *reader) readUnfiled(ctx context.Context) error {
	if len(r.collections) == 0 {
		return nil
	}
	cards, err := list[card](ctx, r.client, "/search/query", url.Values{"q": {"boardCount = 0"}, "showArchived": {"false"}})
	if err != nil {
		return fmt.Errorf("listing the cards in no folder: %w", err)
	}
	for _, c := range cards {
		if c.Collection == nil || !r.collected[c.Collection.ID] {
			continue
		}
		r.addCard(c, c.Collection.ID, "")
	}
	return nil
}

func (r *reader) build() *pluginsdk.DiscoveryResult {
	cfg := r.config
	result := &pluginsdk.DiscoveryResult{}
	seen := map[[3]string]bool{}
	edge := func(source, target, kind string) {
		key := [3]string{source, target, kind}
		if source != "" && target != "" && source != target && !seen[key] {
			seen[key] = true
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
		}
	}
	stat := func(mrn string, n *int64) {
		if n != nil && *n >= 0 {
			result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: "card_count", Value: float64(*n)})
		}
	}

	collMRN := map[string]string{}
	for _, c := range r.collections {
		mrn := cfg.AssetMRN(collectionType, provider, c.ID)
		collMRN[c.ID] = mrn
		metadata := map[string]any{"collection_id": c.ID, "public_cards_enabled": c.PublicCardsEnabled}
		setIf(metadata, "collection_type", strings.ToLower(c.CollectionType))
		if c.SyncType != "" && c.SyncType != "MANUAL" {
			setIf(metadata, "sync_type", strings.ToLower(c.SyncType))
		}
		if c.VerificationInterval > 0 {
			metadata["verification_interval_days"] = c.VerificationInterval
		}
		setIf(metadata, "created_at", c.DateCreated)
		link := appURL("collections", c.Slug)
		setIf(metadata, "url", link)
		result.Assets = append(result.Assets, r.asset(collectionType, oneLine(c.Name), mrn, strings.TrimSpace(c.Description), link, metadata))
		stat(mrn, c.Cards)
	}

	isHome := func(id string) bool {
		f := r.folderByID[id]
		return f != nil && (f.folder.Home || r.homes[f.coll] == id)
	}
	folderMRN := map[string]string{}
	for _, f := range r.folders {
		if !isHome(f.folder.ID) {
			folderMRN[f.folder.ID] = cfg.AssetMRN(folderType, provider, f.folder.ID)
		}
	}
	for _, f := range r.folders {
		mrn := folderMRN[f.folder.ID]
		if mrn == "" {
			continue
		}
		metadata := map[string]any{"folder_id": f.folder.ID, "collection_id": f.coll}
		parent := folderMRN[f.parent]
		if parent != "" {
			metadata["parent_folder_id"] = f.parent
		}
		setIf(metadata, "updated_at", f.folder.LastModified)
		link := appURL("folders", f.folder.Slug)
		setIf(metadata, "url", link)
		result.Assets = append(result.Assets, r.asset(folderType, titleOr(f.folder.Title), mrn, strings.TrimSpace(f.folder.Description), link, metadata))
		if parent != "" {
			edge(parent, mrn, containsEdge)
		} else {
			edge(collMRN[f.coll], mrn, containsEdge)
		}
		stat(mrn, f.folder.NumberOfFacts)
	}

	cardMRN := map[string]string{}
	byKey := map[string]string{}
	for _, c := range r.cards {
		mrn := cfg.AssetMRN(cardType, provider, c.card.ID)
		cardMRN[c.card.ID] = mrn
		byKey[c.card.ID] = mrn
		if k := slugKey(c.card.Slug); k != "" {
			byKey[k] = mrn
		}
	}
	for _, cc := range r.cards {
		c := cc.card
		mrn := cardMRN[c.ID]
		metadata := map[string]any{"card_id": c.ID, "collection_id": cc.coll}
		var folders []string
		for _, id := range cc.folders {
			if folderMRN[id] != "" {
				folders = append(folders, id)
			}
		}
		sort.Strings(folders)
		if len(folders) > 0 {
			metadata["folder_ids"] = folders
		}
		var tags []string
		for _, t := range c.Tags {
			if v := oneLine(t.Value); v != "" {
				tags = append(tags, v)
			}
		}
		sort.Strings(tags)
		if tags = slices.Compact(tags); len(tags) > 0 {
			metadata["tags"] = tags
		}
		setIf(metadata, "verification_state", strings.ToLower(c.VerificationState))
		if c.VerificationState != "TRUSTED" {
			setIf(metadata, "verification_reason", strings.ToLower(c.VerificationReason))
		}
		setIf(metadata, "verification_type", strings.ToLower(c.VerificationType))
		if c.VerificationInterval > 0 {
			metadata["verification_interval_days"] = c.VerificationInterval
		}
		setIf(metadata, "last_verified", c.LastVerified)
		setIf(metadata, "next_verification", c.NextVerification)
		if cfg.IncludePeople {
			setIf(metadata, "owner", c.Owner.name())
			setIf(metadata, "last_verified_by", c.LastVerifiedBy.name())
			var names []string
			for _, v := range c.Verifiers {
				if n := v.name(); n != "" {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			names = slices.Compact(names)
			if len(names) > maxNames {
				names = names[:maxNames]
			}
			if len(names) > 0 {
				metadata["verifiers"] = names
			}
		}
		setIf(metadata, "share_status", strings.ToLower(c.ShareStatus))
		setIf(metadata, "created_at", c.DateCreated)
		setIf(metadata, "updated_at", c.LastModified)
		link := appURL("card", c.Slug)
		setIf(metadata, "url", link)
		result.Assets = append(result.Assets, r.asset(cardType, titleOr(c.Title), mrn, "", link, metadata))
		if len(folders) == 0 {
			edge(collMRN[cc.coll], mrn, containsEdge)
		}
		for _, id := range folders {
			edge(folderMRN[id], mrn, containsEdge)
		}
		if !cfg.IncludeContent && !cfg.IncludeLinks {
			continue
		}
		text, hrefs := htmlToMarkdown(c.Content)
		if cfg.IncludeLinks {
			for _, h := range hrefs {
				if target := byKey[cardLinkKey(h)]; target != "" {
					edge(mrn, target, referencesEdge)
				}
			}
		}
		if cfg.IncludeContent && text != "" {
			result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(text, maxContentBytes), Source: provider})
			if r.limits.everybody(cc.coll) {
				result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
			} else {
				metadata["text_closed_reason"] = closedReason
			}
		}
	}
	return result
}

func titleOr(title string) string {
	if t := oneLine(title); t != "" {
		return t
	}
	return "Untitled"
}

func setIf(metadata map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		metadata[key] = value
	}
}

func (r *reader) asset(assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(r.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Guru", Icon: "guru", URL: link}}
	}
	return asset
}
