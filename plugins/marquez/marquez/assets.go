package marquez

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// This file turns a Marquez dataset or job into an asset. Marquez keeps the OpenLineage facets of each one's current version, so what an asset says is read from the same facets Marmot's OpenLineage endpoint reads (internal/core/lineage/openlineage_facets.go), leaving out what drifts from run to run: dataset versions, row counts and sizes, and the latest run.

// column is one column of a dataset's current schema.
type column struct {
	Name        string   `json:"column_name"`
	Type        string   `json:"data_type"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// datasetAsset builds the asset for a dataset and returns the key it is found under.
func datasetAsset(ds dataset, zone string) (pluginsdk.Asset, datasetKey) {
	ol := &Dataset{Namespace: ds.Namespace, Name: ds.Name, Facets: ds.Facets}
	id := identifyDataset(ol, producerOf(ds.Facets))
	m := id.MRN
	if zone != "" {
		m = withZone(m, zone)
	}
	name := id.Name
	f := ds.Facets
	metadata := map[string]any{"namespace": ds.Namespace, "openlineage_name": ds.Name}
	setString(metadata, "marquez_type", ds.Type)
	if ds.SourceName != "" && ds.SourceName != "default" {
		metadata["source_name"] = ds.SourceName
	}
	if ds.PhysicalName != "" && ds.PhysicalName != ds.Name {
		metadata["physical_name"] = ds.PhysicalName
	}
	addOwners(metadata, facetMap(f, "ownership"))
	if dt := facetMap(f, "datasetType"); dt != nil {
		setFacetString(metadata, "dataset_type", dt["datasetType"])
		setFacetString(metadata, "dataset_subtype", dt["subType"])
	}
	if st := facetMap(f, "storage"); st != nil {
		setFacetString(metadata, "storage_layer", st["storageLayer"])
		setFacetString(metadata, "file_format", st["fileFormat"])
	}
	if src := facetMap(f, "dataSource"); src != nil {
		if uri, _ := src["uri"].(string); cleanURI(uri) != "" {
			metadata["data_source"] = cleanURI(uri)
		}
		if n, _ := src["name"].(string); n != "" && !strings.Contains(n, "://") {
			metadata["data_source_name"] = n
		}
	}
	if c := facetMap(f, "catalog"); c != nil {
		setFacetString(metadata, "catalog_framework", c["framework"])
		setFacetString(metadata, "catalog_type", c["type"])
		setFacetString(metadata, "catalog_name", c["name"])
	}
	if lc := facetMap(f, "lifecycleStateChange"); lc != nil {
		setFacetString(metadata, "lifecycle_state", lc["lifecycleStateChange"])
	}

	a := pluginsdk.Asset{
		MRN:       &m,
		Name:      &name,
		Type:      id.Type,
		Providers: []string{id.Provider},
		Metadata:  metadata,
		Tags:      dedupe(append(append([]string{}, ds.Tags...), tagsFromFacet(facetMap(f, "tags"))...)),
	}
	if d := describe(f, ds.Description); d != nil {
		a.Description = d
	}
	if q := facetMap(f, "sql"); q != nil {
		if query, _ := q["query"].(string); query != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &query, &lang
		}
	}
	if zone == "" && len(id.Legacy) > 0 {
		a.PreviousMRNs = id.Legacy
	}
	if cols := columns(ds.Fields); len(cols) > 0 {
		if err := pluginsdk.SetColumns(&a, cols); err != nil {
			// Only strings go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	return a, datasetKey{ds.Namespace, ds.Name}
}

// columns is a dataset's current schema in Marquez's order, with Marquez's column tags.
func columns(fields []datasetField) []column {
	out := make([]column, 0, len(fields))
	for _, f := range fields {
		if f.Name == "" {
			continue
		}
		c := column{Name: f.Name, Type: "unknown", Tags: dedupe(f.Tags)}
		if f.Type != nil && *f.Type != "" {
			c.Type = *f.Type
		}
		if f.Description != nil {
			c.Description = *f.Description
		}
		if len(c.Tags) == 0 {
			c.Tags = nil
		}
		out = append(out, c)
	}
	return out
}

// openLineageJobName is the job name the producer sent. Marquez files a job whose run names a parent as <parent>.<name> unless the name already starts with the parent's, and shows the rest as simpleName. Airflow, Spark and most producers already prefix child jobs with the parent, so the Marquez name is the one they sent; dbt sends model names without it, so for a dbt job the simple name is.
func openLineageJobName(j job) string {
	if j.ParentJobName == nil || j.SimpleName == "" || j.SimpleName == j.Name {
		return j.Name
	}
	ev := RunEvent{Job: Job{Facets: j.Facets}, Producer: producerOf(j.Facets)}
	if jobProvider(&ev) == ProviderDBT {
		return j.SimpleName
	}
	return j.Name
}

// jobEvent is the event naming reads for a job: its facets, the producer that wrote them and the latest run's facets, which say whether it had a parent.
func jobEvent(j job, runFacets map[string]interface{}) *RunEvent {
	return &RunEvent{
		Producer: producerOf(j.Facets, runFacets),
		Run:      Run{Facets: runFacets},
		Job:      Job{Namespace: j.Namespace, Name: openLineageJobName(j), Facets: j.Facets},
	}
}

// integration is the jobType facet's integration, in upper case.
func (e *RunEvent) integration() string {
	jt := facetMap(e.Job.Facets, "jobType")
	s, _ := jt["integration"].(string)
	return strings.ToUpper(s)
}

// jobAsset builds the asset for a job. airflowDAG is set for a job Marquez knows only as the parent of Airflow tasks.
func jobAsset(j job, airflowDAG bool, zone string) pluginsdk.Asset {
	var runFacets map[string]interface{}
	if j.LatestRun != nil {
		runFacets = j.LatestRun.Facets
	}
	ev := jobEvent(j, runFacets)
	id := identifyJob(ev)
	if airflowDAG && facetMap(j.Facets, "jobType") == nil {
		id = jobIdentity{Provider: ProviderAirflow, Type: AssetTypeDAG, Name: j.Name, MRN: openLineageMRN(AssetTypeDAG, ProviderAirflow, j.Namespace, j.Name)}
	}
	m := id.MRN
	if zone != "" {
		m = withZone(m, zone)
	}
	name := id.Name
	f := j.Facets
	metadata := map[string]any{"namespace": j.Namespace, "job_name": ev.Job.Name, "job_type": id.Type}
	setString(metadata, "marquez_type", j.Type)
	if ev.Job.Name != j.Name {
		metadata["marquez_name"] = j.Name
	}
	if j.ParentJobName != nil {
		setString(metadata, "parent_job", *j.ParentJobName)
	}
	location := ""
	if j.Location != nil {
		location = cleanAddress(*j.Location, true)
		setString(metadata, "location", location)
	}
	if loc := facetMap(f, "sourceCodeLocation"); loc != nil {
		setString(metadata, "source_code_url", facetAddress(loc["url"]))
		setString(metadata, "source_code_repo_url", facetAddress(loc["repoUrl"]))
		setFacetString(metadata, "source_code_path", loc["path"])
		setFacetString(metadata, "source_code_version", loc["version"])
		setFacetString(metadata, "source_code_branch", loc["branch"])
		setFacetString(metadata, "source_code_tag", loc["tag"])
	}
	if jt := facetMap(f, "jobType"); jt != nil {
		setFacetString(metadata, "processing_type", jt["processingType"])
		setFacetString(metadata, "integration", jt["integration"])
	}
	addOwners(metadata, facetMap(f, "ownership"))

	a := pluginsdk.Asset{
		MRN:       &m,
		Name:      &name,
		Type:      id.Type,
		Providers: []string{id.Provider},
		Metadata:  metadata,
		Tags:      dedupe(append(append([]string{}, j.Tags...), tagsFromFacet(facetMap(f, "tags"))...)),
	}
	if d := describe(f, j.Description); d != nil {
		a.Description = d
	}
	if q := facetMap(f, "sql"); q != nil {
		if query, _ := q["query"].(string); query != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &query, &lang
		}
		setFacetString(metadata, "sql_dialect", q["dialect"])
	}
	if sc := facetMap(f, "sourceCode"); sc != nil {
		if code, _ := sc["sourceCode"].(string); code != "" {
			lang, _ := sc["language"].(string)
			lang = strings.ToLower(lang)
			if lang == "" {
				lang = "text"
			}
			a.Query, a.QueryLanguage = &code, &lang
		}
	}
	if u, err := url.Parse(location); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Source code", URL: location}}
	}
	if zone == "" && len(id.Legacy) > 0 {
		a.PreviousMRNs = id.Legacy
	}
	return a
}

// withZone puts zone on an MRN in place of any host hint.
func withZone(m, zone string) string {
	parsed, err := mrn.ParseMRN(m)
	if err != nil {
		return m
	}
	return parsed.WithZone(zone).String()
}

// describe is the documentation facet's description, or Marquez's own when there is no facet.
func describe(facets map[string]interface{}, fallback *string) *string {
	if doc := facetMap(facets, "documentation"); doc != nil {
		if d, _ := doc["description"].(string); d != "" {
			return &d
		}
	}
	if fallback != nil && *fallback != "" {
		return fallback
	}
	return nil
}

// producerOf is the producer that wrote a set of facets, read from their _producer fields: the jobType facet's first, then the first facet's in name order.
func producerOf(facetSets ...map[string]interface{}) string {
	for _, facets := range facetSets {
		if p, _ := facetMap(facets, "jobType")["_producer"].(string); p != "" {
			return p
		}
		keys := make([]string, 0, len(facets))
		for k := range facets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p, _ := facetMap(facets, k)["_producer"].(string); p != "" {
				return p
			}
		}
	}
	return ""
}

// addOwners records every owner the ownership facet names, and the first as owner, as the OpenLineage endpoint does.
func addOwners(metadata map[string]any, ownership map[string]interface{}) {
	if ownership == nil {
		return
	}
	list, _ := ownership["owners"].([]interface{})
	var names []string
	for _, o := range list {
		if m, ok := o.(map[string]interface{}); ok {
			if n, _ := m["name"].(string); n != "" {
				names = append(names, n)
			}
		}
	}
	if len(names) > 0 {
		metadata["owner"] = names[0]
		metadata["owners"] = names
	}
}

// tagsFromFacet turns a tags facet into tags: key:value, or the key alone when the value is true. A tag scoped to one field is about a column, so it is left out.
func tagsFromFacet(tags map[string]interface{}) []string {
	if tags == nil {
		return nil
	}
	list, _ := tags["tags"].([]interface{})
	var out []string
	for _, t := range list {
		m, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		if field, _ := m["field"].(string); field != "" {
			continue
		}
		key, _ := m["key"].(string)
		value, _ := m["value"].(string)
		if key == "" {
			continue
		}
		if value == "" || strings.EqualFold(value, "true") {
			out = append(out, key)
		} else {
			out = append(out, key+":"+value)
		}
	}
	return out
}

// facetAddress is an address from a facet without anything in it that can hold a secret.
func facetAddress(v any) string {
	raw, _ := v.(string)
	return cleanAddress(raw, true)
}

func setFacetString(m map[string]any, key string, v interface{}) {
	if s, ok := v.(string); ok && s != "" {
		m[key] = s
	}
}
