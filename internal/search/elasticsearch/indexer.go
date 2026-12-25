package elasticsearch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/rs/zerolog/log"
)

// docID returns the document ID for a given type and entity ID.
func docID(entityType, entityID string) string {
	return entityType + ":" + entityID
}

// isRefusal reports whether a status says that the document itself is at fault, so that sending it again is of no use.
func isRefusal(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge
}

// failure marks a failed write as one that a reindex can make good, unless the index refused the document. Without an answer the status is 0.
func failure(status int, err error) error {
	if isRefusal(status) {
		return err
	}
	return fmt.Errorf("%w: %w", search.ErrIndexUnavailable, err)
}

// statusOf is the status of an answer, 0 without one.
func statusOf(answer opensearchapi.Inspect) int {
	if answer.Response == nil {
		return 0
	}
	return answer.Response.StatusCode
}

// newestWins has the index keep the document of the latest version, whatever the order they arrive in. A write that comes too late is answered with a conflict, which is no failure.
const newestWins = "external_gte"

// Index indexes a single document.
func (c *Client) Index(ctx context.Context, doc search.SearchDocument) error {
	body, err := json.Marshal(documentToMap(doc))
	if err != nil {
		return fmt.Errorf("marshaling document %s:%s: %w", doc.Type, doc.EntityID, err)
	}

	version := int(doc.Version)
	resp, err := c.es.Index(ctx, opensearchapi.IndexReq{
		Index:      c.index,
		DocumentID: docID(doc.Type, doc.EntityID),
		Body:       bytes.NewReader(body),
		Params:     opensearchapi.IndexParams{Version: &version, VersionType: newestWins},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = statusOf(resp.Inspect())
		}
		if status == http.StatusConflict {
			return nil
		}
		return fmt.Errorf("indexing document %s:%s: %w", doc.Type, doc.EntityID, failure(status, err))
	}

	return nil
}

// BulkIndex indexes multiple documents using the bulk API, in smaller parts when they are too large for one request.
func (c *Client) BulkIndex(ctx context.Context, docs []search.SearchDocument) error {
	if len(docs) == 0 {
		return nil
	}

	var buf bytes.Buffer
	for _, doc := range docs {
		id := docID(doc.Type, doc.EntityID)
		meta, err := json.Marshal(map[string]any{
			"index": map[string]any{"_id": id, "version": doc.Version, "version_type": newestWins},
		})
		if err != nil {
			return fmt.Errorf("marshaling bulk meta for %s: %w", id, err)
		}
		body, err := json.Marshal(documentToMap(doc))
		if err != nil {
			return fmt.Errorf("marshaling document %s: %w", id, err)
		}
		buf.Write(meta)
		buf.WriteByte('\n')
		buf.Write(body)
		buf.WriteByte('\n')
	}

	res, err := c.es.Bulk(ctx, opensearchapi.BulkReq{
		Index: c.index,
		Body:  &buf,
	})
	if err != nil {
		status := 0
		if res != nil {
			status = statusOf(res.Inspect())
		}
		if status == http.StatusRequestEntityTooLarge && len(docs) > 1 {
			half := len(docs) / 2
			return errors.Join(c.BulkIndex(ctx, docs[:half]), c.BulkIndex(ctx, docs[half:]))
		}
		return fmt.Errorf("bulk indexing: %w", failure(status, err))
	}

	if res.Errors {
		var failed []string
		worst := http.StatusBadRequest
		for _, item := range res.Items {
			for _, op := range item {
				if op.Error == nil || op.Status == http.StatusConflict {
					continue
				}
				failed = append(failed, fmt.Sprintf("%s: %s", op.ID, op.Error.Reason))
				if !isRefusal(op.Status) {
					worst = op.Status
				}
			}
		}
		if len(failed) > 0 {
			return failure(worst, fmt.Errorf("bulk indexing completed with errors: %s", strings.Join(failed, "; ")))
		}
	}

	return nil
}

// Delete removes a document from the index, unless it has a later version. One that is not there is a success.
func (c *Client) Delete(ctx context.Context, entityType, entityID string, version int64) error {
	at := int(version)
	resp, err := c.es.Document.Delete(ctx, opensearchapi.DocumentDeleteReq{
		Index:      c.index,
		DocumentID: docID(entityType, entityID),
		Params:     opensearchapi.DocumentDeleteParams{Version: &at, VersionType: newestWins},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = statusOf(resp.Inspect())
		}
		if status == http.StatusNotFound || status == http.StatusConflict {
			return nil
		}
		return fmt.Errorf("deleting document %s:%s: %w", entityType, entityID, failure(status, err))
	}

	return nil
}

// Search executes a search query. When nothing holds every word of it, the closest is searched for: words spelled much like them, or all but one of several. A filter that leaves out what does hold them brings up nothing else instead.
func (c *Client) Search(ctx context.Context, filter search.Filter) ([]*search.Result, int, *search.Facets, error) {
	query := buildSearchQuery(filter, textQuery)
	// Which documents say that they are partitioned, those with words, is quicker to ask alone
	folded, err := c.fold(ctx, query, filter, wordsQuery)
	if err != nil {
		return nil, 0, nil, err
	}
	if folded != nil {
		query = folded
	}
	results, total, facets, err := c.search(ctx, query)
	if err != nil || total > 0 || !hasCloseMatches(filter.Query) {
		return results, total, facets, err
	}
	visible := search.VisibleTypes(filter.Viewer)
	if len(filter.AssetTypes)+len(filter.Providers)+len(filter.Tags) > 0 || (len(filter.Types) > 0 && len(filter.Types) < len(visible)) {
		everywhere := search.Filter{Query: filter.Query, Types: visible, HiddenAssets: filter.HiddenAssets}
		if _, elsewhere, _, err := c.search(ctx, buildSearchQuery(everywhere, textQuery)); err != nil || elsewhere > 0 {
			return results, total, facets, err
		}
	}
	// Misspelled words take long to find and seldom find a partitioned table, so its partitions are looked for beside the search, which is made again when there are any
	query = buildSearchQuery(filter, closestQuery)
	failed := make(chan error, 1)
	go func() {
		failed <- fault.Try(nil, "Looking for the partitions of a search failed", func() (err error) {
			folded, err = c.fold(ctx, query, filter, closestQuery)
			return err
		})
	}()
	results, total, facets, err = c.search(ctx, query)
	if foldErr := <-failed; err != nil || foldErr != nil {
		return nil, 0, nil, cmp.Or(err, foldErr)
	}
	if total == 0 || folded == nil {
		return results, total, facets, nil
	}
	return c.search(ctx, folded)
}

// maxTables is how many partitioned tables a search asks for at once, the most an index returns.
const maxTables = 10000

// fold is a query without the partitions of the tables that a text finds, or nil when there are none to leave out.
func (c *Client) fold(ctx context.Context, query map[string]any, filter search.Filter, text func(string) clause) (map[string]any, error) {
	if len(filter.Types) > 0 && !slices.Contains(filter.Types, search.ResultTypeAsset) {
		return nil, nil
	}
	found, _, _, err := c.search(ctx, map[string]any{
		"query":            clause{"bool": clause{"filter": []any{clause{"term": clause{"partitioned": true}}, buildSearchQuery(filter, text)["query"]}}},
		"size":             maxTables,
		"track_total_hits": false,
		"_source":          []string{"type", "entity_id", "name"},
	})
	if err != nil {
		return nil, err
	}
	tables := make([]asset.NamedTable, 0, len(found))
	for _, t := range found {
		tables = append(tables, asset.NamedTable{ID: t.ID, Name: t.Name})
	}
	out := partitionsOf(asset.NewFold(search.AskedName(filter.Query), nil, tables))
	if len(out) == 0 {
		return nil, nil
	}
	folded := maps.Clone(query)
	folded["query"] = clause{"bool": clause{"must": query["query"], "must_not": out}}
	return folded, nil
}

func (c *Client) search(ctx context.Context, query map[string]any) ([]*search.Result, int, *search.Facets, error) {
	body, err := json.Marshal(query)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("marshaling search query: %w", err)
	}

	res, err := c.es.Search(ctx, &opensearchapi.SearchReq{
		Indices: []string{c.index},
		Body:    bytes.NewReader(body),
	})
	if err != nil {
		return nil, 0, nil, fmt.Errorf("executing search: %w", err)
	}

	results := make([]*search.Result, 0, len(res.Hits.Hits))
	for _, hit := range res.Hits.Hits {
		results = append(results, hitToResult(hit))
	}

	facets := extractFacets(res.Aggregations)
	total := res.Hits.Total.Value

	return results, total, facets, nil
}

// addWordFields adds the fields of wordMappings to an index that is there already. Without the right to do so Elasticsearch adds them itself as documents come in, only without stemming.
func (c *Client) addWordFields(ctx context.Context) {
	body, err := json.Marshal(map[string]any{"properties": wordMappings()})
	if err == nil {
		_, err = c.es.Indices.Mapping.Put(ctx, opensearchapi.MappingPutReq{Indices: []string{c.index}, Body: bytes.NewReader(body)})
	}
	if err != nil {
		log.Warn().Err(err).Str("index", c.index).Msg("Failed to add the fields for whole words to the search index")
	}
}

// isSelfMade reports whether Elasticsearch made the index by itself from the first of Marmot's documents, as it does when somebody deletes the index while Marmot runs. The fields that Marmot filters and sorts by are then text, which no index of Marmot's has.
func (c *Client) isSelfMade(ctx context.Context) (bool, error) {
	res, err := c.es.Indices.Mapping.Get(ctx, &opensearchapi.MappingGetReq{Indices: []string{c.index}})
	if err != nil {
		return false, fmt.Errorf("reading the mapping of the search index: %w", err)
	}
	for _, index := range res.GetIndices() {
		var mapping struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(index.Mappings, &mapping); err != nil {
			return false, fmt.Errorf("reading the mapping of the search index: %w", err)
		}
		for _, field := range []string{"type", "entity_id", "url_path"} {
			if mapping.Properties[field].Type != "text" {
				return false, nil
			}
		}
	}
	return len(res.GetIndices()) > 0, nil
}

// CreateIndex creates the search index with mappings and settings, or adds
// the fields that an index of an earlier release lacks.
func (c *Client) CreateIndex(ctx context.Context) error {
	err := c.createIndex(ctx)
	if err != nil && strings.Contains(err.Error(), "resource_already_exists_exception") {
		// Another server made it in between, or Elasticsearch had just started and not loaded it yet
		return c.createIndex(ctx)
	}
	return err
}

func (c *Client) createIndex(ctx context.Context) error {
	existsResp, err := c.es.Indices.Exists(ctx, opensearchapi.IndicesExistsReq{
		Indices: []string{c.index},
	})
	if existsResp != nil && existsResp.StatusCode == http.StatusOK {
		selfMade, err := c.isSelfMade(ctx)
		if err != nil {
			return err
		}
		if !selfMade {
			c.addWordFields(ctx)
			return nil
		}
		log.Warn().Str("index", c.index).Msg("The search index was deleted and Elasticsearch made one of its own, which cannot be searched - making it again")
		if _, err := c.es.Indices.Delete(ctx, opensearchapi.IndicesDeleteReq{Indices: []string{c.index}}); err != nil {
			return fmt.Errorf("deleting the index that Elasticsearch made: %w", err)
		}
	} else if err != nil && (existsResp == nil || existsResp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("checking index existence: %w", err)
	}

	createBody, err := json.Marshal(map[string]any{
		"settings": c.buildIndexSettings(),
		"mappings": buildTypeMappings(),
	})
	if err != nil {
		return fmt.Errorf("marshaling index body: %w", err)
	}

	_, err = c.es.Indices.Create(ctx, opensearchapi.IndicesCreateReq{
		Index: c.index,
		Body:  bytes.NewReader(createBody),
	})
	if err != nil {
		return fmt.Errorf("creating index: %w", err)
	}

	return nil
}

// maxListed is how many entries are listed at once, well below what an index allows.
const maxListed = 1000

// Entities lists what the index holds in order, after the given entry or from the start.
func (c *Client) Entities(ctx context.Context, after *search.EntityRef, limit int) ([]search.EntityRef, error) {
	if after == nil {
		// A search only sees what was written before the last refresh
		if _, err := c.es.Indices.Refresh(ctx, &opensearchapi.IndicesRefreshReq{Index: []string{c.index}}); err != nil {
			log.Warn().Err(err).Msg("Could not refresh the search index, entries written in the last moments may be left out of the clean-up")
		}
	}
	query := map[string]any{
		"size":    min(limit, maxListed),
		"query":   map[string]any{"bool": map[string]any{"filter": []any{map[string]any{"exists": map[string]any{"field": "type"}}, map[string]any{"exists": map[string]any{"field": "entity_id"}}}}},
		"_source": []string{"type", "entity_id"},
		"sort":    []any{map[string]any{"type": "asc"}, map[string]any{"entity_id": "asc"}},
	}
	if after != nil {
		query["search_after"] = []string{after.Type, after.ID}
	}
	body, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("marshaling the list query: %w", err)
	}
	res, err := c.es.Search(ctx, &opensearchapi.SearchReq{Indices: []string{c.index}, Body: bytes.NewReader(body)})
	if err != nil {
		return nil, fmt.Errorf("listing the search index: %w", err)
	}
	refs := make([]search.EntityRef, 0, len(res.Hits.Hits))
	for _, hit := range res.Hits.Hits {
		found := hitToResult(hit)
		refs = append(refs, search.EntityRef{Type: string(found.Type), ID: found.ID})
	}
	return refs, nil
}

// indexVersion is the version of what documentToMap writes, kept with the mapping of an index that a full reindex has filled. Raise it when a search needs a field that older documents lack, and every index is filled again once.
const indexVersion = 3

// Current reports whether a full reindex has filled the index with this version of the documents.
func (c *Client) Current(ctx context.Context) (bool, error) {
	res, err := c.es.Indices.Mapping.Get(ctx, &opensearchapi.MappingGetReq{Indices: []string{c.index}})
	if err != nil {
		if res != nil && statusOf(res.Inspect()) == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("reading the version of the search index: %w", err)
	}
	for _, index := range res.GetIndices() {
		var mapping struct {
			Meta struct {
				Version int `json:"marmot_version"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(index.Mappings, &mapping); err != nil {
			return false, fmt.Errorf("reading the version of the search index: %w", err)
		}
		// A later release's index holds all that this one needs, as when a release is rolled back
		if mapping.Meta.Version < indexVersion {
			return false, nil
		}
	}
	return len(res.GetIndices()) > 0, nil
}

// MarkCurrent notes that a full reindex has filled the index.
func (c *Client) MarkCurrent(ctx context.Context) error {
	body := fmt.Sprintf(`{"_meta":{"marmot_version":%d}}`, indexVersion)
	if _, err := c.es.Indices.Mapping.Put(ctx, opensearchapi.MappingPutReq{Indices: []string{c.index}, Body: strings.NewReader(body)}); err != nil {
		return fmt.Errorf("writing the version of the search index: %w", err)
	}
	return nil
}

// documentToMap converts a SearchDocument to a map for JSON serialization.
func documentToMap(doc search.SearchDocument) map[string]interface{} {
	about := slices.Concat([]string{deref(doc.Description), deref(doc.AssetType)}, doc.Providers)
	// A name is also found by its parts written as one word, and an MRN by its path, such as shop.public.orders
	joined := strings.ReplaceAll(search.Words(doc.Name), " ", "")
	_, path, _ := strings.Cut(strings.TrimPrefix(deref(doc.MRN), "mrn://"), "/")
	words := slices.Concat([]string{doc.Name, joined, path}, about, doc.Tags, []string{deref(doc.Documentation), doc.Columns})
	for _, v := range doc.Metadata {
		words = append(words, fmt.Sprintf("%v", v))
	}
	m := map[string]interface{}{
		"type":       doc.Type,
		"entity_id":  doc.EntityID,
		"name":       doc.Name,
		"url_path":   doc.URLPath,
		"updated_at": doc.UpdatedAt.Format(time.RFC3339),
		"exact_name": strings.ToLower(doc.Name),
		"names":      search.Words(doc.Name),
		"about":      search.IndexedWords(strings.Join(about, " ")),
		"words":      search.IndexedWords(strings.Join(words, " ")),
	}

	if doc.Description != nil {
		m["description"] = *doc.Description
	}
	if doc.AssetType != nil {
		m["asset_type"] = *doc.AssetType
	}
	if doc.PrimaryProvider != nil {
		m["primary_provider"] = *doc.PrimaryProvider
	}
	if len(doc.Providers) > 0 {
		m["providers"] = doc.Providers
	}
	if len(doc.Tags) > 0 {
		m["tags"] = doc.Tags
	}
	if len(doc.PartitionOf) > 0 {
		m["partition_of"] = doc.PartitionOf
	}
	if _, split := doc.Metadata["partition_key"]; split && deref(doc.AssetType) == "Table" {
		m["partitioned"] = true
	}
	if doc.MRN != nil {
		m["mrn"] = *doc.MRN
	}
	if doc.CreatedBy != nil {
		m["created_by"] = *doc.CreatedBy
	}
	if doc.CreatedAt != nil {
		m["created_at"] = doc.CreatedAt.Format(time.RFC3339)
	}
	if doc.Documentation != nil {
		m["documentation"] = *doc.Documentation
	}
	if len(doc.Metadata) > 0 {
		flat := make(map[string]interface{}, len(doc.Metadata))
		for k, v := range doc.Metadata {
			// Replace dots in keys — ES/OS interpret them as nested objects,
			// which conflicts with the text dynamic template.
			safeKey := strings.ReplaceAll(k, ".", "_")
			flat[safeKey] = fmt.Sprintf("%v", v)
		}
		m["metadata"] = flat
	}

	return m
}

func hitToResult(hit opensearchapi.SearchHit) *search.Result {
	source := map[string]interface{}{}
	if len(hit.Source) > 0 {
		_ = json.Unmarshal(hit.Source, &source)
	}

	result := &search.Result{
		Type: search.ResultType(getString(source, "type")),
		ID:   getString(source, "entity_id"),
		Name: getString(source, "name"),
		URL:  getString(source, "url_path"),
		Rank: hit.Score,
	}

	if desc, ok := source["description"].(string); ok {
		result.Description = &desc
	}

	if updatedStr, ok := source["updated_at"].(string); ok {
		if t, err := time.Parse(time.RFC3339, updatedStr); err == nil {
			result.UpdatedAt = &t
		}
	}

	// Build metadata to match PG result format
	metadata := make(map[string]interface{})
	metadata["id"] = result.ID
	metadata["name"] = result.Name
	if result.Description != nil {
		metadata["description"] = *result.Description
	}
	if result.UpdatedAt != nil {
		metadata["updated_at"] = *result.UpdatedAt
	}
	if v, ok := source["asset_type"].(string); ok {
		metadata["type"] = v
	}
	if v, ok := source["primary_provider"].(string); ok {
		metadata["primary_provider"] = v
	}
	if v := getStringSlice(source, "providers"); len(v) > 0 {
		metadata["providers"] = v
	}
	if v := getStringSlice(source, "tags"); len(v) > 0 {
		metadata["tags"] = v
	}
	if v, ok := source["mrn"].(string); ok {
		metadata["mrn"] = v
	}
	if v, ok := source["created_by"].(string); ok {
		metadata["created_by"] = v
	}
	result.Metadata = metadata

	return result
}

// termsAggregation matches the response shape of a `terms` aggregation.
type termsAggregation struct {
	Buckets []struct {
		Key      string `json:"key"`
		DocCount int    `json:"doc_count"`
	} `json:"buckets"`
}

func extractFacets(raw json.RawMessage) *search.Facets {
	facets := &search.Facets{
		Types:      make(map[search.ResultType]int),
		AssetTypes: []search.FacetValue{},
		Providers:  []search.FacetValue{},
		Tags:       []search.FacetValue{},
	}

	if len(raw) == 0 {
		return facets
	}

	var aggs struct {
		Types      termsAggregation `json:"types"`
		AssetTypes termsAggregation `json:"asset_types"`
		Providers  termsAggregation `json:"providers"`
		Tags       termsAggregation `json:"tags"`
	}
	if err := json.Unmarshal(raw, &aggs); err != nil {
		return facets
	}

	for _, b := range aggs.Types.Buckets {
		facets.Types[search.ResultType(b.Key)] = b.DocCount
	}
	for _, b := range aggs.AssetTypes.Buckets {
		facets.AssetTypes = append(facets.AssetTypes, search.FacetValue{Value: b.Key, Count: b.DocCount})
	}
	for _, b := range aggs.Providers.Buckets {
		facets.Providers = append(facets.Providers, search.FacetValue{Value: b.Key, Count: b.DocCount})
	}
	for _, b := range aggs.Tags.Buckets {
		facets.Tags = append(facets.Tags, search.FacetValue{Value: b.Key, Count: b.DocCount})
	}

	return facets
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func getStringSlice(m map[string]interface{}, key string) []string {
	v, ok := m[key]
	if !ok {
		return nil
	}
	arr, ok := v.([]interface{})
	if !ok {
		return nil
	}
	result := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			result = append(result, s)
		}
	}
	return result
}
