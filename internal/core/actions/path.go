package actions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// How a change reaches its target. The strongest witness is the plugin, which looks at the live object and refuses a change something else would undo. The catalog is a second one: it can be hours old and cannot tell which tools a manager undoes, so what it says never refuses a direct change and never lets one through. It makes a person look, every time.

// Paths, as Proposal.Path records them. It is empty for a change planned before paths were kept.
const (
	// PathDirect acts on the target itself.
	PathDirect = "direct"
	// PathSource changes the repository that defines another asset, Proposal.ForTarget, where the catalog says it does.
	PathSource = "change_source"
	// PathBreakGlass acts on the target itself although something else manages it, with a tool made for that.
	PathBreakGlass = "break_glass"
)

// breakGlassTool begins the name of every tool that is made to go round what manages its target. A released plugin SDK has no other way to say so.
const breakGlassTool = "break_glass_"

// FollowUpOpen and FollowUpDone are what Proposal.FollowUp says of a change that went round what manages its target.
const (
	FollowUpOpen = "open"
	FollowUpDone = "done"
)

// FromCatalog is an Evidence that was read from the catalog.
const FromCatalog = "catalog"

// Evidence is one thing that says what manages an asset, in a line a person can check.
type Evidence struct {
	From string `json:"from" enums:"catalog"`
	Says string `json:"says"`
	// Manager is what manages it in a word or two, as in Argo CD (payments). Empty when Says is not about one, and on changes from before it was kept.
	Manager string `json:"manager,omitempty"`
	// About is the MRN of the asset it is about, empty when several fit the target, and Ref that of the asset that manages it, when the catalog has one.
	About string `json:"about"`
	Ref   string `json:"ref,omitempty"`
}

// maxEvidence bounds what is kept of an asset that names more managers than anyone would read.
const maxEvidence = 10

// ManagedByOther reports whether something other than p's tool defines its target, or may, so the change could be undone. A self-healing one, such as a restart, leaves nothing behind to undo.
func (p *Proposal) ManagedByOther() bool {
	return p.Reversibility != string(pluginsdk.ReversibilitySelfHealing) &&
		slices.ContainsFunc(p.PathEvidence, func(e Evidence) bool { return e.About == p.TargetMRN })
}

// managedReason and unclearReason are why a change that could run by itself waits when ManagedByOther.
const (
	managedReason = "Something else manages its target"
	unclearReason = "More than one asset fits its target"
)

// findPath fills in p's asset, path and evidence from its plan. It can only raise what p needs.
func (s *Service) findPath(ctx context.Context, p *Proposal) error {
	p.Path, p.PathEvidence, p.TargetMRN = PathDirect, []Evidence{}, ""
	if p.ApprovalReason == managedReason || p.ApprovalReason == unclearReason {
		p.ApprovalReason = ""
	}
	target, fits, err := targetAsset(ctx, s.db, p)
	if err != nil {
		return err
	}
	if fits > 1 {
		p.PathEvidence = append(p.PathEvidence, Evidence{From: FromCatalog, Says: fmt.Sprintf("%d assets in the catalog fit this target, so Marmot cannot tell what manages it", fits)})
	}
	if target != nil {
		p.TargetMRN = target.mrn
		if p.PathEvidence, _, err = managers(ctx, s.db, target); err != nil {
			return err
		}
	}
	if p.ForTarget != "" && p.ForTarget != p.TargetMRN {
		if err := s.throughSource(ctx, p); err != nil {
			return err
		}
	}
	// One of a lower risk is an ordinary tool, whatever it is called
	if strings.HasPrefix(p.Action, breakGlassTool) && p.Risk >= int(pluginsdk.RiskDestructive) {
		p.Path = PathBreakGlass
	}
	if p.ManagedByOther() && p.approvalsFloor == 0 {
		p.approvalsFloor = 1
		why := managedReason
		if p.TargetMRN == "" {
			why = unclearReason
		}
		p.ApprovalReason = cmp.Or(p.ApprovalReason, why)
	}
	return nil
}

// throughSource checks a change that is said to be for another asset: it must be to the repository the catalog says defines that asset, where the catalog says so at all.
func (s *Service) throughSource(ctx context.Context, p *Proposal) error {
	asset, err := assetByMRN(ctx, s.db, p.ForTarget)
	if err != nil {
		return err
	}
	if asset == nil {
		return refused("Nothing was changed: the catalog has no asset %q for it to be about.", cleanLine(p.ForTarget, 512))
	}
	evidence, repositories, err := managers(ctx, s.db, asset)
	if err != nil {
		return err
	}
	p.PathEvidence = append(p.PathEvidence, evidence...)
	if len(repositories) == 0 {
		return nil
	}
	mine, err := s.targetsRepository(ctx, p)
	if err != nil {
		return err
	}
	unsure := false
	for _, r := range repositories {
		switch same := strings.EqualFold(r.path, mine.path); {
		case same && r.host != "" && strings.EqualFold(r.host, mine.host):
			p.Path = PathSource
			return nil
		case same && (r.host == "" || mine.host == ""):
			unsure = true
		}
	}
	if !unsure {
		return &pathRefusal{Refusal{Message: fmt.Sprintf("Nothing was changed: %s is defined in %s, and this is a change to %s.", cleanLine(asset.name, 255), namesOf(repositories, mine.path), cleanLine(p.Target, 255))}}
	}
	return nil
}

// pathRefusal is a Refusal of the way a change was to be made.
type pathRefusal struct{ Refusal }

func (r *pathRefusal) Unwrap() error { return &r.Refusal }

type catalogued struct {
	mrn, name, kind string
	metadata        map[string]any
}

func scanCatalogued(r pgx.CollectableRow) (*catalogued, error) {
	var a catalogued
	return &a, r.Scan(&a.mrn, &a.name, &a.kind, &a.metadata)
}

func assetByMRN(ctx context.Context, q Queryer, mrn string) (*catalogued, error) {
	rows, err := q.Query(ctx, `SELECT mrn, name, type, metadata FROM assets WHERE mrn = $1 AND NOT is_stub`, mrn)
	if err == nil {
		var a *catalogued
		if a, err = pgx.CollectExactlyOneRow(rows, scanCatalogued); err == nil {
			return a, nil
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // no such asset is an answer
	}
	return nil, fmt.Errorf("reading an asset: %w", err)
}

// targetsRepository is the repository p's plan is about, with its host where p's own pipeline catalogs it with an address.
func (s *Service) targetsRepository(ctx context.Context, p *Proposal) (repository, error) {
	out := repository{path: targetRepository(p.Target)}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT COALESCE(a.metadata->>'url', a.metadata->>'web_url', '') FROM asset_schedules l JOIN assets a ON a.id = l.asset_id
		WHERE l.schedule_id::text = $1 AND NOT a.is_stub AND LOWER(a.type) = 'repository' AND LOWER(a.name) = LOWER($2) LIMIT 2`, p.PipelineID, out.path)
	if err != nil {
		return out, fmt.Errorf("looking for a change's repository: %w", err)
	}
	urls, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, fmt.Errorf("looking for a change's repository: %w", err)
	}
	if len(urls) == 1 {
		out.host = repositoryOf(urls[0]).host
	}
	return out, nil
}

// targetAsset is the asset p's plan is about and how many fit, nil unless one does: the asset p's own pipeline catalogs with the target's type and name. Plugin SDK v0.1.4 has no field for a target's MRN, and a guess between two assets is none. A plugin that does name an MRN may only confirm what is found here by name: two Kubernetes workloads can have one MRN, and their names keep the slash that tells them apart.
func targetAsset(ctx context.Context, q Queryer, p *Proposal) (*catalogued, int, error) {
	name := p.Target
	// Most plugins write the kind before the name, as in deployment/payments/api
	if first, rest, ok := strings.Cut(p.Target, "/"); ok && rest != "" && suits(p.TargetKind, first) {
		name = rest
	}
	if name == "" || p.TargetKind == "" {
		return nil, 0, nil
	}
	// A pipeline that is told its cluster's name puts it before every name
	rows, err := q.Query(ctx, `
		SELECT a.mrn, a.name, a.type, a.metadata FROM asset_schedules l JOIN assets a ON a.id = l.asset_id
		WHERE l.schedule_id::text = $1 AND NOT a.is_stub AND (a.name = $2 OR right(a.name, length($2) + 1) = '/' || $2) ORDER BY a.mrn`, p.PipelineID, name)
	if err != nil {
		return nil, 0, fmt.Errorf("looking for a change's target: %w", err)
	}
	found, err := pgx.CollectRows(rows, scanCatalogued)
	if err != nil {
		return nil, 0, fmt.Errorf("looking for a change's target: %w", err)
	}
	found = slices.DeleteFunc(found, func(a *catalogued) bool { return !suits(p.TargetKind, a.kind) })
	if len(found) != 1 {
		return nil, len(found), nil
	}
	return found[0], 1, nil
}

// managers returns what the catalog says manages a, and the repositories it says define it.
func managers(ctx context.Context, q Queryer, a *catalogued) (evidence []Evidence, repositories []repository, err error) {
	evidence = []Evidence{}
	add := func(by, says, ref string) {
		e := Evidence{From: FromCatalog, Says: cleanLine(says, 500), Manager: cleanLine(by, 200), About: a.mrn, Ref: ref}
		if len(evidence) < maxEvidence && !slices.Contains(evidence, e) {
			evidence = append(evidence, e)
		}
	}
	defined := func(url string) {
		if r := repositoryOf(url); r.path != "" && !slices.Contains(repositories, r) {
			repositories = append(repositories, r)
		}
	}
	for _, m := range namedManagers(a.metadata) {
		add(m.title("Another tool"), m.says(), "")
		// It may be a file, as for a compose project
		if strings.Contains(m.source, "@") || strings.Contains(m.source, "://") {
			defined(m.source)
		}
	}
	// What deploys it, and what that is fed from
	rows, err := q.Query(ctx, `
		SELECT DISTINCT d.mrn, d.name, d.type, d.metadata, COALESCE(r.name, ''), COALESCE(r.type, ''), COALESCE(r.metadata->>'url', '')
		FROM lineage_edges e JOIN assets d ON d.mrn = e.source_mrn
			LEFT JOIN lineage_edges f ON f.target_mrn = d.mrn AND f.type = 'FEEDS' LEFT JOIN assets r ON r.mrn = f.source_mrn
		WHERE e.target_mrn = $1 AND e.type = 'DEPLOYS' ORDER BY 1, 5 LIMIT 100`, a.mrn)
	if err != nil {
		return nil, nil, fmt.Errorf("reading what deploys an asset: %w", err)
	}
	var (
		by                     catalogued
		fedBy, fedByType, from string
	)
	if _, err = pgx.ForEachRow(rows, []any{&by.mrn, &by.name, &by.kind, &by.metadata, &fedBy, &fedByType, &from}, func() error {
		says := fmt.Sprintf("%s %s deploys it", by.kind, by.name)
		var shown []string
		for _, url := range repoURLs(by.metadata) {
			if s := shownURL(url); s != "" {
				shown = append(shown, s)
			}
			if text(by.metadata, "chart") == "" {
				defined(url)
			}
		}
		if len(shown) > 0 {
			says += " from " + listed(shown)
		}
		if path := text(by.metadata, "path"); path != "" {
			says += ", folder " + path
		}
		add(by.kind+" "+by.name, says, by.mrn)
		// A chart or an image repository feeds it too, and is not where someone would change it
		if strings.EqualFold(fedByType, "Repository") || strings.EqualFold(fedByType, "GitRepository") {
			defined(cmp.Or(from, fedBy))
		}
		by.metadata = nil
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("reading what deploys an asset: %w", err)
	}
	return evidence, repositories, nil
}

// manager is one manager an asset's own metadata names.
type manager struct{ by, name, namespace, key, source string }

var managerTitles = map[string]string{"argocd": "Argo CD", "flux": "Flux", "helm": "Helm", "kustomize": "Kustomize", "compose": "Docker Compose", "portainer": "Portainer", "watchtower": "Watchtower", "operator": "An operator"}

// title is the manager with the name it has there, and unknown for one that is not known.
func (m manager) title(unknown string) string {
	out := cmp.Or(managerTitles[strings.ToLower(m.by)], m.by, unknown)
	if m.name != "" {
		out += " (" + strings.TrimPrefix(m.namespace+"/"+m.name, "/") + ")"
	}
	return out
}

func (m manager) says() string {
	out := m.title("Something") + " manages it"
	if m.key != "" {
		out += ", by " + m.key
	}
	return out
}

// managerKeys are the labels and annotations that name a manager, for an asset whose plugin does not list its managers itself.
var managerKeys = map[string]string{
	"argocd.argoproj.io/instance": "argocd", "argocd.argoproj.io/tracking-id": "argocd",
	"kustomize.toolkit.fluxcd.io/name": "flux", "helm.toolkit.fluxcd.io/name": "flux", "meta.helm.sh/release-name": "helm",
}

// namedManagers reads the managed_by list a plugin keeps on an asset or, without one, the labels it copied. An entry that cannot be read still counts as a manager.
func namedManagers(metadata map[string]any) []manager {
	var out []manager
	if list, ok := metadata["managed_by"].([]any); ok {
		for _, e := range list {
			m, _ := e.(map[string]any)
			out = append(out, manager{by: text(m, "manager"), name: text(m, "name"), namespace: text(m, "namespace"), key: cmp.Or(text(m, "key"), text(m, "evidence")), source: raw(m, "source")})
		}
		return out
	}
	for _, in := range []string{"labels", "annotations"} {
		m, _ := metadata[in].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(managerKeys)) {
			if v := text(m, k); v != "" {
				name, _, _ := strings.Cut(v, ":")
				out = append(out, manager{by: managerKeys[k], name: name, key: k})
			}
		}
		if by := text(m, "app.kubernetes.io/managed-by"); by != "" && len(out) == 0 {
			out = append(out, manager{by: by, key: "app.kubernetes.io/managed-by"})
		}
	}
	return out
}

func raw(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func text(m map[string]any, key string) string { return cleanLine(raw(m, key), 300) }

// repoURLs are the addresses an application is deployed from, one for each of its sources, as they are and not yet fit to show.
func repoURLs(metadata map[string]any) []string {
	var out []string
	if one, _ := metadata["repo_url"].(string); one != "" {
		return []string{one}
	}
	many, _ := metadata["repo_urls"].([]any)
	for _, u := range many {
		if u, _ := u.(string); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// repository is where something is defined. host is empty where only the name is known.
type repository struct{ host, path string }

// namesOf names repositories, with the host of one whose name alone would read as if it were other.
func namesOf(rs []repository, other string) string {
	names := make([]string, 0, len(rs))
	for _, r := range rs {
		name := r.path
		if strings.EqualFold(r.path, other) {
			name = r.host + "/" + r.path
		}
		names = append(names, name)
	}
	return listed(names)
}

// bareURL is an address without its scheme and without what can hold a secret: a user and password, a query and a fragment. Where an @ comes after the first ? or #, nothing tells a password from a query, so nothing of it is kept.
func bareURL(url string) (scheme, rest string) {
	rest = strings.TrimSpace(url)
	if s, r, ok := strings.Cut(rest, "://"); ok {
		scheme, rest = s, r
	}
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		if strings.Contains(rest[i:], "@") {
			return "", ""
		}
		rest = rest[:i]
	}
	return scheme, rest[strings.LastIndex(rest, "@")+1:]
}

// ShownURL is an address fit to show: without a user, a password, a query or a fragment.
func ShownURL(url string) string { return shownURL(url) }

func shownURL(url string) string {
	scheme, rest := bareURL(url)
	if scheme != "" {
		rest = scheme + "://" + rest
	}
	return cleanLine(rest, 300)
}

// repositoryOf reads a repository's host and path from its address, such as https://host/acme/deploy.git or git@host:acme/deploy, or its path from its name.
func repositoryOf(url string) repository {
	scheme, rest := bareURL(url)
	host, path := "", rest
	first, after, _ := strings.Cut(rest, "/")
	switch name, start, scp := strings.Cut(first, ":"); {
	case scheme != "":
		host, path = name, after
	case scp:
		host, path = name, strings.TrimSuffix(start+"/"+after, "/")
	case strings.Contains(url, "@") || strings.Contains(first, "."):
		host, path = first, after
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if !strings.Contains(path, "/") {
		return repository{}
	}
	return repository{host: cleanLine(host, 255), path: cleanLine(path, 300)}
}

// targetRepository is the repository a target such as acme/deploy:main or acme/deploy#12 is in.
func targetRepository(target string) string {
	if i := strings.IndexAny(target, ":#!@"); i >= 0 {
		target = target[:i]
	}
	return strings.TrimSpace(target)
}

// evidenceJSON is p's evidence as it is saved, which is never null.
func evidenceJSON(p *Proposal) (json.RawMessage, error) {
	if len(p.PathEvidence) == 0 {
		return json.RawMessage(`[]`), nil
	}
	return json.Marshal(p.PathEvidence)
}
