package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/bsontype"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// sampleTimeout bounds the sample and index reads of one collection, so a slow collection cannot hold up the rest of discovery.
const sampleTimeout = 30 * time.Second

// fieldStats is what the sample showed about one field path: the types it held and in how many documents it had a value other than null.
type fieldStats struct {
	types   map[string]bool
	present int
}

// sampleResult is what one collection's sample gave: its columns, how many distinct fields it held before the column cap and whether the read stopped early.
type sampleResult struct {
	columns    []pluginsdk.Column
	fields     int
	incomplete bool
}

// sampleColumns infers a collection's columns from a sample of its documents: up to sampleSize documents (the whole collection when it is 0), drawn with $sample when random sampling is on and in natural order otherwise, within sampleTimeout. Nested documents add dotted columns for their fields. A read that stops early, such as a whole collection that outlasts the timeout, keeps the columns of the documents already read and is marked incomplete.
func (s *Source) sampleColumns(ctx context.Context, coll *mongo.Collection) (sampleResult, error) {
	ctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()

	var cursor *mongo.Cursor
	var err error
	if s.config.UseRandomSampling && s.sampleSize > 0 {
		cursor, err = coll.Aggregate(ctx, mongo.Pipeline{{{Key: "$sample", Value: bson.D{{Key: "size", Value: s.sampleSize}}}}})
	} else {
		opts := options.Find()
		if s.sampleSize > 0 {
			opts.SetLimit(int64(s.sampleSize))
		}
		cursor, err = coll.Find(ctx, bson.D{}, opts)
	}
	if err != nil {
		return sampleResult{}, fmt.Errorf("sampling documents: %w", err)
	}
	defer cursor.Close(context.Background())

	stats := map[string]*fieldStats{}
	docs := 0
	for cursor.Next(ctx) {
		docs++
		collectFields("", cursor.Current, stats)
	}
	var result sampleResult
	if err := cursor.Err(); err != nil {
		if docs == 0 {
			return sampleResult{}, fmt.Errorf("reading sampled documents: %w", err)
		}
		log.Warn().Err(err).Str("collection", coll.Name()).Int("documents", docs).Msg("Schema sampling was cut short; keeping the columns of the documents read")
		result.incomplete = true
	}
	if docs == 0 {
		return result, nil
	}
	result.columns = inferColumns(stats, docs)
	result.fields = len(result.columns)
	if limit := s.config.MaxColumns; limit > 0 && len(result.columns) > limit {
		result.columns = result.columns[:limit]
	}
	return result, nil
}

// collectFields records the type of every field of doc under prefix, descending into nested documents.
func collectFields(prefix string, doc bson.Raw, stats map[string]*fieldStats) {
	elems, err := doc.Elements()
	if err != nil {
		return
	}
	for _, e := range elems {
		path := e.Key()
		if prefix != "" {
			path = prefix + "." + path
		}
		st, ok := stats[path]
		if !ok {
			st = &fieldStats{types: map[string]bool{}}
			stats[path] = st
		}
		v := e.Value()
		if v.Type == bsontype.Null || v.Type == bsontype.Undefined {
			continue
		}
		st.present++
		st.types[typeName(v.Type)] = true
		if nested, ok := v.DocumentOK(); ok {
			collectFields(path, nested, stats)
		}
	}
}

// inferColumns turns the sampled field statistics into columns in name order: data_type lists every type seen joined by |, and a field is nullable when some sampled document lacks it or holds null there.
func inferColumns(stats map[string]*fieldStats, docs int) []pluginsdk.Column {
	paths := make([]string, 0, len(stats))
	for p := range stats {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	columns := make([]pluginsdk.Column, 0, len(paths))
	for _, p := range paths {
		st := stats[p]
		types := make([]string, 0, len(st.types))
		for t := range st.types {
			types = append(types, t)
		}
		sort.Strings(types)
		dataType := strings.Join(types, "|")
		if dataType == "" {
			dataType = "null"
		}
		columns = append(columns, pluginsdk.Column{
			Name:       p,
			DataType:   dataType,
			Nullable:   st.present < docs,
			PrimaryKey: p == "_id",
		})
	}
	return columns
}

// typeName is MongoDB's own alias for a BSON type, the name the $type operator takes.
func typeName(t bsontype.Type) string {
	switch t {
	case bsontype.Double:
		return "double"
	case bsontype.String:
		return "string"
	case bsontype.EmbeddedDocument:
		return "object"
	case bsontype.Array:
		return "array"
	case bsontype.Binary:
		return "binData"
	case bsontype.ObjectID:
		return "objectId"
	case bsontype.Boolean:
		return "bool"
	case bsontype.DateTime:
		return "date"
	case bsontype.Regex:
		return "regex"
	case bsontype.JavaScript, bsontype.CodeWithScope:
		return "javascript"
	case bsontype.Int32:
		return "int"
	case bsontype.Timestamp:
		return "timestamp"
	case bsontype.Int64:
		return "long"
	case bsontype.Decimal128:
		return "decimal"
	case bsontype.MinKey:
		return "minKey"
	case bsontype.MaxKey:
		return "maxKey"
	}
	return t.String()
}

// collectionIndex is one index as the schema records it.
type collectionIndex struct {
	Name          string `json:"name"`
	Fields        string `json:"fields"`
	Unique        bool   `json:"unique,omitempty"`
	Sparse        bool   `json:"sparse,omitempty"`
	TTL           *int64 `json:"ttl,omitempty"`
	PartialFilter string `json:"partial_filter,omitempty"`
}

// listIndexes reads a collection's indexes in the order the server lists them; the _id index is unique although its spec does not say so.
func (s *Source) listIndexes(ctx context.Context, coll *mongo.Collection) ([]collectionIndex, error) {
	ctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()

	cursor, err := coll.Indexes().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing indexes: %w", err)
	}
	defer cursor.Close(ctx)

	var indexes []collectionIndex
	for cursor.Next(ctx) {
		raw := cursor.Current
		idx := collectionIndex{}
		if v, err := raw.LookupErr("name"); err == nil {
			idx.Name, _ = v.StringValueOK()
		}
		if v, err := raw.LookupErr("key"); err == nil {
			if keyDoc, ok := v.DocumentOK(); ok {
				var weights bson.Raw
				if w, err := raw.LookupErr("weights"); err == nil {
					weights, _ = w.DocumentOK()
				}
				idx.Fields = indexFields(keyDoc, weights)
			}
		}
		if v, err := raw.LookupErr("unique"); err == nil {
			idx.Unique, _ = v.BooleanOK()
		}
		if idx.Name == "_id_" {
			idx.Unique = true
		}
		if v, err := raw.LookupErr("sparse"); err == nil {
			idx.Sparse, _ = v.BooleanOK()
		}
		if v, err := raw.LookupErr("expireAfterSeconds"); err == nil {
			// Zero is a real TTL, expiring each document at the date in its field, so it is kept.
			if n, ok := v.AsInt64OK(); ok {
				idx.TTL = &n
			}
		}
		if v, err := raw.LookupErr("partialFilterExpression"); err == nil {
			if doc, ok := v.DocumentOK(); ok {
				if b, err := bson.MarshalExtJSON(doc, false, false); err == nil {
					idx.PartialFilter = string(b)
				}
			}
		}
		indexes = append(indexes, idx)
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("reading indexes: %w", err)
	}
	return indexes, nil
}

// indexFields renders an index key document as field:direction pairs in key order, such as name:1,score:-1. A text index keys on MongoDB's internal _fts and _ftsx fields, so its text fields are read from its weights instead and render as field:text, after any plain key fields that prefix it.
func indexFields(key, weights bson.Raw) string {
	elems, err := key.Elements()
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(elems))
	for _, e := range elems {
		switch e.Key() {
		case "_fts":
			if weightElems, err := weights.Elements(); err == nil {
				for _, w := range weightElems {
					parts = append(parts, w.Key()+":text")
				}
			}
			continue
		case "_ftsx":
			continue
		}
		v := e.Value()
		var dir string
		switch v.Type {
		case bsontype.String:
			dir = v.StringValue()
		default:
			if n, ok := v.AsInt64OK(); ok {
				dir = fmt.Sprintf("%d", n)
			} else {
				dir = v.String()
			}
		}
		parts = append(parts, e.Key()+":"+dir)
	}
	return strings.Join(parts, ",")
}

// describeCollection adds the sampled columns and the indexes of a collection to its asset's schema when those options are on; a failure is logged and leaves the asset without them.
func (s *Source) describeCollection(ctx context.Context, coll *mongo.Collection, asset *pluginsdk.Asset) {
	if s.config.SampleSchema {
		sample, err := s.sampleColumns(ctx, coll)
		if err != nil {
			log.Warn().Err(err).Str("collection", coll.Name()).Msg("Failed to sample the collection's schema")
		}
		if len(sample.columns) > 0 {
			if err := pluginsdk.SetColumns(asset, sample.columns); err != nil {
				log.Warn().Err(err).Str("collection", coll.Name()).Msg("Failed to set columns")
			}
		}
		if asset.Metadata == nil {
			asset.Metadata = map[string]interface{}{}
		}
		if sample.incomplete {
			asset.Metadata["schema_sample_incomplete"] = true
		}
		if sample.fields > len(sample.columns) {
			asset.Metadata["schema_truncated"] = true
			asset.Metadata["schema_field_count"] = sample.fields
		}
	}
	if s.config.IncludeIndexes {
		indexes, err := s.listIndexes(ctx, coll)
		if err != nil {
			log.Warn().Err(err).Str("collection", coll.Name()).Msg("Failed to list the collection's indexes")
			return
		}
		if len(indexes) == 0 {
			return
		}
		b, err := json.Marshal(indexes)
		if err != nil {
			return
		}
		if asset.Schema == nil {
			asset.Schema = map[string]string{}
		}
		asset.Schema["indexes"] = string(b)
	}
}
