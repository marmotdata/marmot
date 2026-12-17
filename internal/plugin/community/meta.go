package community

import (
	"encoding/json"
	"fmt"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/safetext"
)

// Caps on the text a community plugin's metadata shows people: its name, description, settings and tools. Longer text is cut, never refused, since it only describes the plugin.
const (
	maxMetaNameBytes        = 100
	maxMetaShortBytes       = 200
	maxMetaDescriptionBytes = 2000
	maxMetaFields           = 500
	maxMetaOptions          = 1000
)

// CleanMeta returns the metadata of a community plugin as Marmot shows it: every text a person or a model reads cleaned of characters a reader cannot see and cut to length, and no more settings or options than a form can hold. What the plugin does is not changed: setting names, types and the tool and trigger names are left as they are, since they are matched against what the plugin was approved with.
func CleanMeta(meta pluginsdk.Meta) pluginsdk.Meta {
	short := func(s string, n int) string { return safetext.Truncate(safetext.Line(s), n) }
	long := func(s string) string { return safetext.Truncate(safetext.Clean(s), maxMetaDescriptionBytes) }
	meta.Name = short(meta.Name, maxMetaNameBytes)
	meta.Description = long(meta.Description)
	meta.Icon = short(meta.Icon, maxMetaShortBytes)
	meta.Category = short(meta.Category, maxMetaShortBytes)
	meta.Status = short(meta.Status, maxMetaShortBytes)
	for i := range meta.Features {
		meta.Features[i] = short(meta.Features[i], maxMetaShortBytes)
	}
	meta.ConfigSpec = cleanFields(meta.ConfigSpec, short, long, 0)
	for i := range meta.AssetSchemas {
		meta.AssetSchemas[i].DisplayName = short(meta.AssetSchemas[i].DisplayName, maxMetaShortBytes)
		meta.AssetSchemas[i].Description = long(meta.AssetSchemas[i].Description)
	}
	for i := range meta.Tools {
		meta.Tools[i].Title = short(meta.Tools[i].Title, maxMetaShortBytes)
		meta.Tools[i].Description = long(meta.Tools[i].Description)
		for j := range meta.Tools[i].Params {
			meta.Tools[i].Params[j].Description = long(meta.Tools[i].Params[j].Description)
		}
	}
	for i := range meta.Triggers {
		meta.Triggers[i].Title = short(meta.Triggers[i].Title, maxMetaShortBytes)
		meta.Triggers[i].Description = long(meta.Triggers[i].Description)
		for j := range meta.Triggers[i].Params {
			meta.Triggers[i].Params[j].Description = long(meta.Triggers[i].Params[j].Description)
		}
	}
	return meta
}

func cleanFields(fields []pluginsdk.ConfigField, short func(string, int) string, long func(string) string, depth int) []pluginsdk.ConfigField {
	if depth > maxDepth {
		return nil
	}
	if len(fields) > maxMetaFields {
		fields = fields[:maxMetaFields]
	}
	for i := range fields {
		f := &fields[i]
		f.Label = short(f.Label, maxMetaShortBytes)
		f.Description = long(f.Description)
		f.Placeholder = short(f.Placeholder, maxMetaShortBytes)
		f.Group = short(f.Group, maxMetaShortBytes)
		if len(f.Options) > maxMetaOptions {
			f.Options = f.Options[:maxMetaOptions]
		}
		for j := range f.Options {
			f.Options[j].Label = short(f.Options[j].Label, maxMetaShortBytes)
		}
		f.Fields = cleanFields(f.Fields, short, long, depth+1)
	}
	return fields
}

// LimitStream holds a query or preview stream from a community plugin to a number of rows and bytes: the first chunk past either fails the stream with an error naming the setting to raise.
func LimitStream(stream pluginsdk.QueryStream, pluginID string, maxRows int, maxBytes int64, rowsSetting, bytesSetting string) pluginsdk.QueryStream {
	return &limitedStream{QueryStream: stream, pluginID: pluginID, maxRows: maxRows, maxBytes: maxBytes, rowsSetting: rowsSetting, bytesSetting: bytesSetting}
}

type limitedStream struct {
	pluginsdk.QueryStream
	pluginID                  string
	maxRows                   int
	maxBytes                  int64
	rowsSetting, bytesSetting string

	mu    sync.Mutex
	rows  int
	bytes int64
}

func (s *limitedStream) Recv() (*pluginsdk.QueryResultChunk, error) {
	chunk, err := s.QueryStream.Recv()
	if err != nil || chunk == nil {
		return chunk, err
	}
	size := 0
	if data, err := json.Marshal(chunk); err == nil {
		size = len(data)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows += len(chunk.Rows)
	s.bytes += int64(size)
	if s.rows > s.maxRows {
		return nil, fmt.Errorf("%w: plugin %s returned more than the %d rows one result may hold; narrow the query, or an administrator can raise plugins.community.limits.%s (now %d)", ErrOverLimit, s.pluginID, s.maxRows, s.rowsSetting, s.maxRows)
	}
	if s.bytes > s.maxBytes {
		return nil, fmt.Errorf("%w: plugin %s returned more than the %d MiB one result may hold; narrow the query, or an administrator can raise plugins.community.limits.%s (now %d)", ErrOverLimit, s.pluginID, s.maxBytes>>20, s.bytesSetting, s.maxBytes)
	}
	return chunk, nil
}
