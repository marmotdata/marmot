package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/mod/semver"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"
	"sigs.k8s.io/yaml"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
	"github.com/marmotdata/marmot/internal/safetext"
)

// AnnotationManifest is the annotation on a community plugin's image index that carries its marmot-plugin.yaml, inside the signed digest, so its permissions can be reviewed before anything is downloaded or run.
const AnnotationManifest = "io.marmotdata.plugin.manifest"

// Tiers of a community plugin.
const (
	// TierCommunity is a plugin listed in the registry, whose listing names the repository that signs it.
	TierCommunity = "community"
	// TierUnlisted is a plugin approved straight from its image, trusted on the repository the administrator named.
	TierUnlisted = "unlisted"
)

// maxIndexBytes caps an image index or manifest read while resolving.
const maxIndexBytes = 4 << 20

// maxEntryBytes caps a registry listing or entry.
const maxEntryBytes = 8 << 20

// RegistryEntry is one plugin in the registry's listing.
type RegistryEntry struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	Tier        string `json:"tier"`
	Repository  struct {
		URL     string      `json:"url"`
		ID      json.Number `json:"id"`
		OwnerID json.Number `json:"owner_id"`
	} `json:"repository"`
	OCI      string `json:"oci"`
	Identity struct {
		Issuer           string `json:"issuer"`
		SignerWorkflow   string `json:"signer_workflow"`
		SourceRepository string `json:"source_repository"`
	} `json:"identity"`
	Versions []RegistryVersion `json:"versions"`
	// Rank orders the listing by popularity, highest first; the registry sets it once it counts installs.
	Rank   float64 `json:"rank,omitempty"`
	Status struct {
		State        string   `json:"state"`
		Problems     []string `json:"problems,omitempty"`
		NewPublisher bool     `json:"new_publisher,omitempty"`
	} `json:"status"`
} // @name CommunityRegistryEntry

// RegistryVersion is one released version in a registry entry.
type RegistryVersion struct {
	Version       string `json:"version"`
	Digest        string `json:"digest"`
	Released      string `json:"released,omitempty"`
	MarmotVersion string `json:"marmot_version,omitempty"`
} // @name CommunityRegistryVersion

// ID is the plugin's community ID.
func (e RegistryEntry) ID() string { return strings.ToLower(e.Namespace + "/" + e.Name) }

// Latest returns the entry's highest version.
func (e RegistryEntry) Latest() (RegistryVersion, bool) {
	var best RegistryVersion
	for _, v := range e.Versions {
		if best.Version == "" || semver.Compare("v"+v.Version, "v"+best.Version) > 0 {
			best = v
		}
	}
	return best, best.Version != ""
}

// Repo is the GitHub repository a plugin is built and signed in.
type Repo struct {
	// Name is "<owner>/<repo>".
	Name    string `json:"name"`
	URL     string `json:"url"`
	ID      string `json:"id"`
	OwnerID string `json:"owner_id"`
} // @name CommunityPluginRepository

// Review is everything an administrator is shown before approving a plugin, worked out without running it: who publishes it, what it is, exactly which image and what it may do.
type Review struct {
	ID          string `json:"id"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	Version     string `json:"version"`
	// Digest is the image index's digest: what is approved, signed and pulled.
	Digest        string `json:"digest"`
	OCIRepository string `json:"oci_repository"`
	Repository    Repo   `json:"repository"`
	// Workflow is the workflow file that signed the image.
	Workflow string `json:"workflow"`
	Tier     string `json:"tier"`
	// SignatureVerified is always true: a plugin whose signature does not verify is never reviewed.
	SignatureVerified bool                  `json:"signature_verified"`
	Permissions       pluginsdk.Permissions `json:"permissions"`
	// Lines say in plain words what the plugin may connect to, read and do.
	Lines []string `json:"lines"`
	// Warnings are reasons to look twice, empty when there are none.
	Warnings []string `json:"warnings"`
	// Notices are the same reasons by kind, with the value each names, so a console can say them in its reader's language.
	Notices []Notice `json:"notices"`
	// Installed is the approved version this would replace, for an update.
	Installed *Record `json:"installed,omitempty"`
	// Growth is what this version may do that the approved one may not, for an update.
	Growth *pluginsdk.PermissionGrowth `json:"growth,omitempty"`
	// Manifest is the plugin's marmot-plugin.yaml as its image carries it.
	Manifest string `json:"manifest"`
} // @name CommunityPluginReview

// The kinds of Notice.
const (
	NoticeUnlisted         = "unlisted"
	NoticeNewPublisher     = "new_publisher"
	NoticeRegistryState    = "registry_state"
	NoticeRegistryProblem  = "registry_problem"
	NoticeLookalike        = "lookalike"
	NoticeResourcesUnshown = "resources_unshown"
	NoticeBroadWildcard    = "broad_wildcard"
	NoticeBlocked          = "blocked"
	NoticeAdvisory         = "advisory"
	NoticeGrown            = "grown"
	NoticeNotAllowed       = "not_allowed"
	NoticeDowngrade        = "downgrade"
)

// Notice is one reason to look twice at a plugin before approving it: Value is what it names (a repository, a state, a built-in plugin or a domain) and Detail is text from the registry or the plugin index, shown as it is.
type Notice struct {
	Kind   string `json:"kind"`
	Value  string `json:"value,omitempty"`
	Detail string `json:"detail,omitempty"`
} // @name CommunityPluginReviewNotice

// warn adds a warning and its notice.
func (r *Review) warn(text string, n Notice) {
	r.Warnings = append(r.Warnings, text)
	r.Notices = append(r.Notices, n)
}

// ErrNotFound is returned, wrapped, for a plugin the registry or the image does not have.
var ErrNotFound = errors.New("community plugin not found")

// ErrBadRef is returned, wrapped, for a reference that is neither a namespace/name nor an image.
var ErrBadRef = errors.New("not a community plugin reference")

var (
	registryRefPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9-]{1,38}$`)
	identityPattern    = regexp.MustCompile(`^(?:https://)?(?:github\.com/)?([A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100})/?$`)
)

// IsRegistryRef reports whether ref names a plugin in the registry, as namespace/name, rather than an image.
func IsRegistryRef(ref string) bool {
	return registryRefPattern.MatchString(ref)
}

// ParseIdentity reads the repository an image's signature must come from, written as github.com/<owner>/<repo>, a URL of it or <owner>/<repo>.
func ParseIdentity(identity string) (string, error) {
	match := identityPattern.FindStringSubmatch(strings.TrimSpace(identity))
	if match == nil {
		return "", fmt.Errorf("--identity is %q; write the GitHub repository that builds the plugin, such as github.com/<owner>/<repo>", identity)
	}
	return strings.TrimSuffix(match[1], ".git"), nil
}

// splitImageRef splits an image reference into its repository and its tag or digest.
func splitImageRef(ref string) (repo, reference string, err error) {
	parsed, err := registry.ParseReference(ref)
	if err != nil || parsed.Reference == "" {
		return "", "", fmt.Errorf("%w: %q is neither namespace/name nor an image such as ghcr.io/<owner>/<repo>:v1.0.0", ErrBadRef, ref)
	}
	return parsed.Registry + "/" + parsed.Repository, parsed.Reference, nil
}

// image is what an image index says about itself.
type image struct {
	digest      string
	version     string
	manifest    string
	annotations map[string]string
}

// readImage resolves reference in repo and reads the annotations of the index it names.
func readImage(ctx context.Context, repo registry.Repository, reference string) (*image, error) {
	desc, err := repo.Resolve(ctx, reference)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNotFound, reference, err)
	}
	if desc.Size > maxIndexBytes {
		return nil, fmt.Errorf("the image index of %s is %d bytes, more than a plugin's needs", reference, desc.Size)
	}
	data, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return nil, fmt.Errorf("reading the image %s: %w", reference, err)
	}
	var index struct {
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("reading the image %s: %w", reference, err)
	}
	img := &image{digest: desc.Digest.String(), annotations: index.Annotations}
	img.version = strings.TrimPrefix(index.Annotations[ocispec.AnnotationVersion], "v")
	img.manifest = index.Annotations[AnnotationManifest]
	if img.version == "" {
		return nil, fmt.Errorf("the image %s carries no %s annotation, so it is not a released community plugin", reference, ocispec.AnnotationVersion)
	}
	if img.manifest == "" {
		return nil, fmt.Errorf("the image %s carries no %s annotation with its marmot-plugin.yaml, so its permissions cannot be shown", reference, AnnotationManifest)
	}
	return img, nil
}

// ParseManifest parses a plugin's marmot-plugin.yaml and refuses a wildcard network rule over a public suffix. A resources declaration, which plugins built with a newer plugin SDK may carry, is set aside rather than refused: this Marmot cannot show it, and the plugin runs under the operator's limits. The second result says whether one was set aside.
func ParseManifest(text string) (*pluginsdk.Manifest, bool, error) {
	manifest, setAside, err := parseManifest(text)
	if err != nil {
		return nil, false, err
	}
	if err := community.CheckWildcards(manifest.Permissions); err != nil {
		return nil, false, fmt.Errorf("plugin manifest: %w", err)
	}
	return manifest, setAside, nil
}

func parseManifest(text string) (*pluginsdk.Manifest, bool, error) {
	manifest, err := pluginsdk.ParseManifest([]byte(text))
	if err == nil {
		return manifest, false, nil
	}
	var generic map[string]any
	if yaml.Unmarshal([]byte(text), &generic) != nil {
		return nil, false, err
	}
	permissions, _ := generic["permissions"].(map[string]any)
	if _, declared := permissions["resources"]; !declared {
		return nil, false, err
	}
	delete(permissions, "resources")
	stripped, marshalErr := yaml.Marshal(generic)
	if marshalErr != nil {
		return nil, false, err
	}
	manifest, err = pluginsdk.ParseManifest(stripped)
	return manifest, err == nil, err
}

// resolveInput is what to resolve: a registry entry's version, or an image with the repository that must have signed it.
type resolveInput struct {
	ociRepo   string
	reference string
	identity  sigstore.Identity
	tier      string
	entry     *RegistryEntry
}

// Resolve works out the review of a plugin without running it. ref is namespace/name for a plugin in the registry, or an image reference such as ghcr.io/<owner>/<repo>:v1.0.0 (or @sha256:...) together with identity, the GitHub repository that must have signed it.
func (m *Manager) Resolve(ctx context.Context, ref, identity string) (*Review, error) {
	in, err := m.resolveInput(ctx, ref, identity)
	if err != nil {
		return nil, err
	}
	return m.review(ctx, in)
}

func (m *Manager) resolveInput(ctx context.Context, ref, identity string) (*resolveInput, error) {
	ref = strings.TrimSpace(ref)
	if IsRegistryRef(ref) {
		if identity != "" {
			return nil, fmt.Errorf("--identity is only for an image reference; a plugin in the registry is signed by the repository its listing names")
		}
		entry, err := m.RegistryEntry(ctx, ref)
		if err != nil {
			return nil, err
		}
		latest, ok := entry.Latest()
		if !ok {
			return nil, fmt.Errorf("%w: %s has no released version in the registry", ErrNotFound, ref)
		}
		repoName, err := ParseIdentity(entry.Identity.SourceRepository)
		if err != nil {
			return nil, fmt.Errorf("the registry entry of %s names no repository", ref)
		}
		if entry.Identity.Issuer != "" && entry.Identity.Issuer != sigstore.GitHubIssuer {
			return nil, fmt.Errorf("the registry entry of %s names a signer other than GitHub Actions", ref)
		}
		return &resolveInput{
			ociRepo:   entry.OCI,
			reference: latest.Digest,
			tier:      TierCommunity,
			entry:     entry,
			identity: sigstore.Identity{
				Repository:   repoName,
				Workflow:     entry.Identity.SignerWorkflow,
				OwnerID:      entry.Repository.OwnerID.String(),
				RepositoryID: entry.Repository.ID.String(),
			},
		}, nil
	}
	ociRepo, reference, err := splitImageRef(ref)
	if err != nil {
		return nil, err
	}
	if identity == "" {
		return nil, fmt.Errorf("an image is approved together with the GitHub repository that signs it: add --identity github.com/<owner>/<repo>")
	}
	repoName, err := ParseIdentity(identity)
	if err != nil {
		return nil, err
	}
	return &resolveInput{ociRepo: ociRepo, reference: reference, tier: TierUnlisted, identity: sigstore.Identity{Repository: repoName}}, nil
}

// review reads the image in, checks its signature and builds the review.
func (m *Manager) review(ctx context.Context, in *resolveInput) (*Review, error) {
	repo, err := m.repository(in.ociRepo)
	if err != nil {
		return nil, err
	}
	img, err := readImage(ctx, repo, in.reference)
	if err != nil {
		return nil, err
	}
	if in.entry != nil {
		if latest, _ := in.entry.Latest(); latest.Version != img.version {
			return nil, fmt.Errorf("the registry lists %s as version %s, but its image says %s", in.entry.ID(), latest.Version, img.version)
		}
	}
	if strings.HasPrefix(in.reference, "v") && strings.TrimPrefix(in.reference, "v") != img.version {
		return nil, fmt.Errorf("the image tagged %s says it is version %s", in.reference, img.version)
	}
	verifier, err := m.verifier()
	if err != nil {
		return nil, err
	}
	verified, err := verifier.Verify(ctx, repo, img.digest, img.version, in.identity)
	if err != nil {
		return nil, fmt.Errorf("the signature of %s@%s does not verify: %w", in.ociRepo, img.digest, err)
	}
	manifest, resourcesSetAside, err := ParseManifest(img.manifest)
	if err != nil {
		return nil, fmt.Errorf("the marmot-plugin.yaml the image carries is not valid: %w", err)
	}
	owner, _, _ := strings.Cut(in.identity.Repository, "/")
	id := strings.ToLower(owner) + "/" + manifest.Name
	if err := plugin.ValidateID(id); err != nil {
		return nil, err
	}
	if in.entry != nil && in.entry.ID() != id {
		return nil, fmt.Errorf("the registry lists %s, but its image is the plugin %s", in.entry.ID(), id)
	}
	review := &Review{
		ID:                id,
		Namespace:         strings.ToLower(owner),
		Name:              manifest.Name,
		DisplayName:       reviewLine(manifest.DisplayName),
		Description:       safetext.Truncate(safetext.Clean(manifest.Description), maxReviewTextBytes),
		Version:           img.version,
		Digest:            img.digest,
		OCIRepository:     in.ociRepo,
		Repository:        Repo{Name: in.identity.Repository, URL: "https://github.com/" + in.identity.Repository, ID: verified.RepositoryID, OwnerID: verified.OwnerID},
		Workflow:          verified.Workflow,
		Tier:              in.tier,
		SignatureVerified: true,
		Permissions:       manifest.Permissions,
		Manifest:          img.manifest,
		Lines:             permissionLines(manifest.Permissions),
		Warnings:          []string{},
		Notices:           []Notice{},
	}
	if in.tier == TierUnlisted {
		review.warn("This plugin is not listed in the plugin registry. You are trusting the repository "+in.identity.Repository+" directly.", Notice{Kind: NoticeUnlisted, Value: in.identity.Repository})
	}
	if in.entry != nil {
		if in.entry.Status.NewPublisher {
			review.warn("The publisher is new to the plugin registry.", Notice{Kind: NoticeNewPublisher})
		}
		if state := reviewLine(in.entry.Status.State); state != "" && state != "listed" {
			review.warn(fmt.Sprintf("The registry marks this plugin as %s.", state), Notice{Kind: NoticeRegistryState, Value: state})
		}
		for _, problem := range in.entry.Status.Problems {
			problem = reviewLine(problem)
			review.warn(problem, Notice{Kind: NoticeRegistryProblem, Detail: problem})
		}
	}
	if core := Lookalike(manifest.Name); core != "" {
		review.warn(fmt.Sprintf("Its name is one letter away from the built-in plugin %s. Check that this is the plugin you meant.", core), Notice{Kind: NoticeLookalike, Value: core})
	}
	if resourcesSetAside {
		review.warn("It declares the memory and processes it expects to need, which this version of Marmot cannot show. It runs under the operator's limits.", Notice{Kind: NoticeResourcesUnshown})
	}
	for _, rule := range manifest.Permissions.Network {
		if strings.HasPrefix(rule.Host, "*.") {
			review.warn(fmt.Sprintf("It may connect to any host under %s, so data it reads could be sent to any of them.", rule.Host[2:]), Notice{Kind: NoticeBroadWildcard, Value: rule.Host[2:]})
		}
	}
	if err := m.checkAllowlist(ctx, id, img.digest, false); errors.Is(err, ErrNotAllowed) {
		review.warn("The operator of this Marmot does not allow this plugin version, so it cannot be approved.", Notice{Kind: NoticeNotAllowed})
	}
	candidate := Record{ID: id, Version: img.version, Digest: img.digest, OwnerID: verified.OwnerID, RepositoryID: verified.RepositoryID}
	blocks := m.currentBlocks()
	if reason := reviewLine(blockFor(blocks, candidate)); reason != "" {
		review.warn("The plugin index blocks it, so it cannot be approved: "+reason+".", Notice{Kind: NoticeBlocked, Detail: reason})
	} else {
		for _, n := range notices(blocks, candidate) {
			detail := reviewLine(n.Detail)
			review.warn(detail+".", Notice{Kind: NoticeAdvisory, Detail: detail})
		}
	}
	if installed, err := m.store.get(ctx, id); err == nil && installed != nil {
		review.Installed = installed
		growth := installed.Permissions.Diff(manifest.Permissions)
		if !growth.Empty() {
			review.Growth = &growth
			review.warn("This version asks for more than the approved one: "+strings.Join(permissionLines(growthPermissions(growth)), "; ")+".", Notice{Kind: NoticeGrown})
		}
		if installed.RepositoryID != verified.RepositoryID || installed.OwnerID != verified.OwnerID {
			return nil, fmt.Errorf("%s is approved from the GitHub repository with ID %s (owner %s), but this image is signed by repository %s (owner %s). A repository that was deleted and recreated, or moved to another owner, is a different publisher: remove the plugin and approve it again", id, installed.RepositoryID, installed.OwnerID, verified.RepositoryID, verified.OwnerID)
		}
	}
	return review, nil
}

// maxReviewLineBytes and maxReviewTextBytes cap the text from a plugin or the registry that a review shows: a name, state or problem on one line, and a description.
const (
	maxReviewLineBytes = 500
	maxReviewTextBytes = 2000
)

// reviewLine is text from a plugin or the registry as a review shows it on one line: without characters a reader cannot see, which could hide or rewrite what is around it, and cut to length.
func reviewLine(s string) string {
	return safetext.Truncate(safetext.Line(s), maxReviewLineBytes)
}

// growthPermissions turns what a version adds into permissions, so it is described the same way.
func growthPermissions(g pluginsdk.PermissionGrowth) pluginsdk.Permissions {
	return pluginsdk.Permissions{Network: g.Network, Files: g.Files, Capabilities: g.Capabilities, SignIn: g.SignIn}
}

// capabilityLines say what each capability lets a plugin do.
var capabilityLines = map[pluginsdk.Capability]string{
	pluginsdk.CapabilityDocumentation: "Adds documentation to the assets it discovers",
	pluginsdk.CapabilityStatistics:    "Adds statistics to the assets it discovers",
	pluginsdk.CapabilityRunHistory:    "Adds run history to the assets it discovers",
	pluginsdk.CapabilityGlossary:      "Creates glossary terms",
	pluginsdk.CapabilityZoneBindings:  "Tells Marmot which zone the hosts it connects to belong to",
	pluginsdk.CapabilityDataPreview:   "Can show sample rows from the systems you connect it to",
	pluginsdk.CapabilityQuery:         "Can run queries against the systems you connect it to",
	pluginsdk.CapabilityTools:         "Adds tools that AI agents can call",
	pluginsdk.CapabilityTriggers:      "Can start runs of its own pipelines",
}

// signInNames name the systems the sign-ins that imply connections sign in to.
var signInNames = map[string]string{
	pluginsdk.HostSignInAWS:         "AWS",
	pluginsdk.HostSignInGoogleCloud: "Google Cloud",
	pluginsdk.HostSignInEntraID:     "Entra ID",
}

// permissionLines describe permissions in plain words.
func permissionLines(p pluginsdk.Permissions) []string {
	lines := []string{}
	for _, rule := range p.Network {
		switch {
		case rule.AnyPublicHost && rule.Port != 0:
			lines = append(lines, fmt.Sprintf("Can connect to any host on the public internet, port %d", rule.Port))
		case rule.AnyPublicHost:
			lines = append(lines, "Can connect to any host on the public internet")
		case strings.HasPrefix(rule.Host, "*."):
			lines = append(lines, fmt.Sprintf("Connects to any host under %s on port %d", rule.Host[2:], rule.Port))
		case rule.Host != "":
			lines = append(lines, fmt.Sprintf("Connects to %s on port %d", rule.Host, rule.Port))
		default:
			port := ""
			switch {
			case rule.Port != 0:
				port = fmt.Sprintf(" on port %d", rule.Port)
			case rule.PortFromConfig != "" && rule.DefaultPort != 0:
				port = fmt.Sprintf(" on the port in its %s setting (if not set, the port the host names or the usual port of an http, https, ws or wss address, otherwise %d)", rule.PortFromConfig, rule.DefaultPort)
			case rule.PortFromConfig != "":
				port = fmt.Sprintf(" on the port in its %s setting", rule.PortFromConfig)
			case rule.DefaultPort != 0:
				port = fmt.Sprintf(" (on the port the setting names or the usual port of an http, https, ws or wss address, otherwise %d)", rule.DefaultPort)
			}
			lines = append(lines, fmt.Sprintf("Connects to the host you set in its %s setting%s", rule.FromConfig, port))
		}
	}
	for _, rule := range p.Files {
		if rule.Writable() {
			lines = append(lines, fmt.Sprintf("Can change files at the path you set in its %s setting", rule.FromConfig))
		} else {
			lines = append(lines, fmt.Sprintf("Reads files at the path you set in its %s setting", rule.FromConfig))
		}
	}
	for _, signIn := range p.SignIn {
		lines = append(lines, "Signs in with "+signIn.String())
	}
	for _, e := range p.ImpliedNetwork() {
		lines = append(lines, fmt.Sprintf("Connects to %s on port %d for its %s sign-in", e.Host, e.Port, signInNames[e.SignIn]))
	}
	if r := p.Resources; r != nil {
		if r.Memory != "" {
			lines = append(lines, fmt.Sprintf("Expects to need up to %s of memory", r.Memory))
		}
		switch {
		case r.Processes == 1:
			lines = append(lines, "Expects to run up to 1 process at once")
		case r.Processes > 1:
			lines = append(lines, fmt.Sprintf("Expects to run up to %d processes at once", r.Processes))
		}
	}
	capabilities := slices.Clone(p.Capabilities)
	slices.Sort(capabilities)
	for _, c := range capabilities {
		if line, ok := capabilityLines[c]; ok {
			lines = append(lines, line)
		} else {
			lines = append(lines, "Uses the "+strings.ReplaceAll(string(c), "_", " ")+" capability")
		}
	}
	return lines
}

// Lookalike returns the built-in plugin whose name is one edit away from name, if there is one.
func Lookalike(name string) string {
	core, err := install.CoreManifest()
	if err != nil {
		return ""
	}
	names := make([]string, 0, len(core.Plugins))
	for n := range core.Plugins {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if n != name && editDistanceOne(n, name) {
			return n
		}
	}
	return ""
}

// editDistanceOne reports whether a and b differ by exactly one insertion, deletion or substitution.
func editDistanceOne(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) == len(b) {
		return a[i+1:] == b[i+1:]
	}
	return a[i:] == b[i+1:]
}

// RegistryEntry reads one plugin's entry from the registry.
func (m *Manager) RegistryEntry(ctx context.Context, id string) (*RegistryEntry, error) {
	var entry RegistryEntry
	if err := m.fetchJSON(ctx, "/community/"+id+".json", &entry); err != nil {
		return nil, err
	}
	if entry.ID() != id {
		return nil, fmt.Errorf("the registry's entry for %s describes %s", id, entry.ID())
	}
	return &entry, nil
}

// Listing reads every plugin the registry lists.
func (m *Manager) Listing(ctx context.Context) ([]RegistryEntry, error) {
	var entries []RegistryEntry
	if err := m.fetchJSON(ctx, "/community.json", &entries); err != nil {
		return nil, err
	}
	m.remember(entries)
	return entries, nil
}

func (m *Manager) fetchJSON(ctx context.Context, path string, into any) error {
	base := strings.TrimSuffix(m.cfg.Settings.RegistryURL, "/")
	if base == "" {
		return fmt.Errorf("no plugin registry is configured (plugins.community.registry_url)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("reading the plugin registry: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: the plugin registry has no %s", ErrNotFound, strings.TrimSuffix(strings.TrimPrefix(path, "/community/"), ".json"))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("reading the plugin registry: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxEntryBytes+1))
	if err != nil {
		return fmt.Errorf("reading the plugin registry: %w", err)
	}
	if len(data) > maxEntryBytes {
		return fmt.Errorf("the plugin registry's answer is larger than %d bytes", maxEntryBytes)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("reading the plugin registry: %w", err)
	}
	return nil
}
