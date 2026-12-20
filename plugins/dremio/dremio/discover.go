package dremio

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// discovery walks the catalog: containers one after another, then each dataset's details, wiki, tags and parents in parallel.
type discovery struct {
	cfg *Config
	c   *client

	assets []pluginsdk.Asset
	// byPath indexes assets by their full path, joined with NUL.
	byPath map[string]int
	edges  []pluginsdk.LineageEdge
	seen   map[string]bool

	// sources holds each source's type and config by name, for native lineage.
	sources map[string]*entity
	// datasets are the datasets found while walking, in walk order.
	datasets []datasetRef
}

type datasetRef struct {
	id       string
	path     []string
	rootType string
}

// datasetDetail is everything read about one dataset.
type datasetDetail struct {
	e           *entity
	wiki        string
	tags        []string
	parents     []parent
	reflections []reflection
}

func newDiscovery(cfg *Config, c *client) *discovery {
	return &discovery{cfg: cfg, c: c, byPath: map[string]int{}, seen: map[string]bool{}, sources: map[string]*entity{}}
}

func pathKey(path []string) string { return strings.Join(path, "\x00") }

func (d *discovery) run(ctx context.Context) error {
	roots, err := d.c.listRoots(ctx)
	if err != nil {
		return err
	}
	sort.SliceStable(roots, func(i, j int) bool { return pathKey(roots[i].Path) < pathKey(roots[j].Path) })
	for _, r := range roots {
		if len(r.Path) != 1 || !d.cfg.wantRoot(r.ContainerType, r.Path[0]) {
			continue
		}
		if err := d.walk(ctx, r.ID, r.ContainerType, nil); err != nil {
			return err
		}
	}

	details, err := d.readDatasets(ctx)
	if err != nil {
		return err
	}
	for i, ref := range d.datasets {
		d.addDataset(ref, details[i])
	}
	if d.cfg.IncludeLineage {
		for i := range d.datasets {
			d.datasetLineage(d.datasets[i], details[i])
		}
	}
	return nil
}

// walk reads a container and everything below it. A container that cannot be read fails the run, so a denied folder never reads as removed.
func (d *discovery) walk(ctx context.Context, id, rootType string, parentPath []string) error {
	e, err := d.c.entityByID(ctx, id)
	if err != nil {
		return fmt.Errorf("reading Dremio container %s: %w", strings.Join(parentPath, "."), err)
	}
	path := e.fullPath()
	if len(path) == 0 {
		return fmt.Errorf("Dremio returned container %s without a path", id)
	}
	description := ""
	if d.cfg.IncludeWikis {
		if description, err = d.c.wiki(ctx, e.ID); err != nil {
			return fmt.Errorf("reading the wiki of %s: %w", dottedPath(path), err)
		}
	}
	switch {
	case len(path) == 1 && rootType == "SOURCE":
		d.sources[path[0]] = e
		m := map[string]any{"source_name": path[0], "source_type": e.Type}
		if e.CreatedAt != "" {
			m["created_at"] = e.CreatedAt
		}
		if cfg := sourceConfigMetadata(e.Config); len(cfg) > 0 {
			m["config"] = cfg
		}
		d.add(typeSource, path, m, description)
	case len(path) == 1:
		m := map[string]any{"space_name": path[0], "space_type": rootType}
		if e.CreatedAt != "" {
			m["created_at"] = e.CreatedAt
		}
		d.add(typeSpace, path, m, description)
	default:
		a := d.add(typeFolder, path, map[string]any{"path": dottedPath(path), "root": path[0], "root_type": rootType}, description)
		d.link(d.mrnAt(path[:len(path)-1]), *a.MRN, "CONTAINS")
	}

	children := append([]child(nil), e.Children...)
	sort.SliceStable(children, func(i, j int) bool { return pathKey(children[i].Path) < pathKey(children[j].Path) })
	for _, ch := range children {
		switch ch.Type {
		case "CONTAINER":
			if err := d.walk(ctx, ch.ID, rootType, path); err != nil {
				return err
			}
		case "DATASET":
			d.datasets = append(d.datasets, datasetRef{id: ch.ID, path: ch.Path, rootType: rootType})
		}
	}
	return nil
}

// readDatasets reads every dataset's details with bounded parallelism. The first failure stops the rest and fails the run.
func (d *discovery) readDatasets(ctx context.Context) ([]datasetDetail, error) {
	out := make([]datasetDetail, len(d.datasets))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	sem := make(chan struct{}, d.cfg.Concurrency)
	for i := range d.datasets {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			detail, err := d.readDataset(ctx, d.datasets[i])
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			out[i] = detail
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *discovery) readDataset(ctx context.Context, ref datasetRef) (datasetDetail, error) {
	label := dottedPath(ref.path)
	e, err := d.c.entityByID(ctx, ref.id)
	if err != nil {
		return datasetDetail{}, fmt.Errorf("reading Dremio dataset %s: %w", label, err)
	}
	detail := datasetDetail{e: e}
	if d.cfg.IncludeWikis {
		if detail.wiki, err = d.c.wiki(ctx, e.ID); err != nil {
			return datasetDetail{}, fmt.Errorf("reading the wiki of %s: %w", label, err)
		}
	}
	if d.cfg.IncludeTags {
		if detail.tags, err = d.c.tags(ctx, e.ID); err != nil {
			return datasetDetail{}, fmt.Errorf("reading the tags of %s: %w", label, err)
		}
	}
	if d.cfg.IncludeReflections {
		if detail.reflections, err = d.c.datasetReflections(ctx, e.ID); err != nil {
			return datasetDetail{}, fmt.Errorf("reading the reflections of %s: %w", label, err)
		}
	}
	if d.cfg.IncludeLineage && e.Type == "VIRTUAL_DATASET" {
		if detail.parents, err = d.c.parents(ctx, e); err != nil {
			return datasetDetail{}, fmt.Errorf("reading the datasets view %s reads: %w", label, err)
		}
	}
	return detail, nil
}

// datasetColumn is a column with Dremio's partitioning flag.
type datasetColumn struct {
	pluginsdk.Column
	Partitioned bool `json:"is_partitioned,omitempty"`
}

func (d *discovery) addDataset(ref datasetRef, detail datasetDetail) {
	e, reflections := detail.e, detail.reflections
	path := e.fullPath()
	if len(path) == 0 {
		path = ref.path
	}
	assetType := typeTable
	if e.Type == "VIRTUAL_DATASET" {
		assetType = typeView
	}
	m := map[string]any{
		"path":           dottedPath(path),
		"qualified_name": qualifiedName(path),
		"dataset_type":   e.Type,
		"root":           path[0],
		"root_type":      ref.rootType,
	}
	if e.CreatedAt != "" {
		m["created_at"] = e.CreatedAt
	}
	if e.Format != nil && e.Format.Type != "" {
		m["format_type"] = e.Format.Type
	}
	if len(e.SQLContext) > 0 {
		m["sql_context"] = dottedPath(e.SQLContext)
	}
	if e.Owner != nil && e.Owner.OwnerID != "" {
		m["owner_id"] = e.Owner.OwnerID
		m["owner_type"] = e.Owner.OwnerType
	}
	if policy := refreshPolicy(e.AccelerationRefreshPolicy); len(policy) > 0 {
		m["acceleration_refresh_policy"] = policy
	}
	if len(reflections) > 0 {
		sort.Slice(reflections, func(i, j int) bool { return reflections[i].ID < reflections[j].ID })
		list := make([]any, len(reflections))
		for i, r := range reflections {
			list[i] = map[string]any{"id": r.ID, "name": r.Name, "type": r.Type, "enabled": r.Enabled}
		}
		m["reflections"] = list
	}
	a := d.add(assetType, path, m, detail.wiki)
	a.Tags = append(a.Tags, detail.tags...)
	if e.SQL != "" {
		sql, lang := e.SQL, "sql"
		a.Query, a.QueryLanguage = &sql, &lang
	}
	if len(e.Fields) > 0 {
		cols := make([]datasetColumn, len(e.Fields))
		for i, f := range e.Fields {
			cols[i] = datasetColumn{Column: pluginsdk.Column{Name: f.Name, DataType: f.Type.String(), Nullable: true, SortingKey: f.IsSorted}, Partitioned: f.IsPartitioned}
		}
		_ = pluginsdk.SetColumns(a, cols)
	}
	d.link(d.mrnAt(path[:len(path)-1]), *a.MRN, "CONTAINS")
}

// refreshPolicy keeps the settings of a dataset's reflection refresh policy.
func refreshPolicy(p map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"activePolicyType", "refreshPeriodMs", "refreshSchedule", "gracePeriodMs", "method", "refreshField", "neverExpire", "neverRefresh"} {
		if v, ok := p[k]; ok && v != nil && v != "" {
			out[k] = v
		}
	}
	return out
}

// datasetLineage links a view to the datasets it reads, and a table in a source to the asset the system behind the source has in Marmot.
func (d *discovery) datasetLineage(ref datasetRef, detail datasetDetail) {
	e := detail.e
	path := e.fullPath()
	if len(path) == 0 {
		path = ref.path
	}
	self := d.mrnAt(path)
	for _, p := range detail.parents {
		// Only datasets this pipeline catalogues are linked, so a source left out of scope leaves no dangling edges.
		if from := d.mrnAt(p.Path); from != "" {
			d.link(from, self, "DEPENDS_ON")
		}
	}
	if e.Type != "PHYSICAL_DATASET" || ref.rootType != "SOURCE" {
		return
	}
	src := d.sources[path[0]]
	if src == nil {
		return
	}
	if native, ok := nativeTable(src.Type, src.Config, path[1:]); ok {
		d.link(nativeMRN(native, d.cfg.SourceZones[path[0]]), self, "FEEDS")
	}
}

func (d *discovery) add(assetType string, path []string, metadata map[string]any, description string) *pluginsdk.Asset {
	name := path[len(path)-1]
	mrnValue := d.cfg.assetMRN(assetType, path...)
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.cfg.Tags, metadata),
	}
	if description = strings.TrimSpace(description); description != "" {
		asset.Description = &description
	}
	d.assets = append(d.assets, asset)
	d.byPath[pathKey(path)] = len(d.assets) - 1
	return &d.assets[len(d.assets)-1]
}

// mrnAt is the MRN of the catalogued object at a path, or "".
func (d *discovery) mrnAt(path []string) string {
	if i, ok := d.byPath[pathKey(path)]; ok {
		return *d.assets[i].MRN
	}
	return ""
}

func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	k := source + "\x00" + target + "\x00" + edgeType
	if d.seen[k] {
		return
	}
	d.seen[k] = true
	d.edges = append(d.edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      d.edges,
		ZoneBindings: []pluginsdk.ZoneBinding{{Provider: provider, Host: d.cfg.zoneHost(), Zone: d.cfg.Zone}},
	}
}
