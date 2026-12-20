package weaviate

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const previewRows = 10

// FetchSampleData returns the properties of a collection's first objects for its preview, never their vectors. On a multi-tenant collection it reads active tenants in name order until it has enough objects.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil {
		return nil, nil, errors.New("no asset given")
	}
	if a.Type != collectionType {
		return nil, nil, fmt.Errorf("%w, not %s assets", errNotCollection, a.Type)
	}
	name, _ := a.Metadata["collection_name"].(string)
	if name == "" && a.Name != nil {
		name = *a.Name
	}
	if name == "" {
		return nil, nil, errors.New("could not tell the collection's name from the asset")
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	return previewCollection(ctx, newConfigClient(ctx, config), name)
}

func previewCollection(ctx context.Context, c *client, name string) ([]string, [][]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cl, err := c.getClass(ctx, name)
	if err != nil {
		return nil, nil, fmt.Errorf("reading Weaviate collection %s: %w", name, err)
	}
	var objs []object
	if cl.multiTenant() {
		tenants, err := c.tenants(ctx, cl.Class)
		if err != nil {
			return nil, nil, fmt.Errorf("listing the tenants of Weaviate collection %s: %w", name, err)
		}
		sort.Slice(tenants, func(i, j int) bool { return tenants[i].Name < tenants[j].Name })
		for _, t := range tenants {
			if len(objs) >= previewRows {
				break
			}
			if t.ActivityStatus != "" && t.ActivityStatus != "HOT" && t.ActivityStatus != "ACTIVE" {
				// Reading a cold tenant would fail, or activate it where automatic activation is on.
				continue
			}
			got, err := c.objects(ctx, cl.Class, t.Name, previewRows-len(objs))
			if err != nil {
				return nil, nil, fmt.Errorf("reading objects of tenant %s in Weaviate collection %s: %w", t.Name, name, err)
			}
			// Weaviate's object list does not say which tenant an object belongs to.
			for i := range got {
				got[i].Tenant = t.Name
			}
			objs = append(objs, got...)
		}
	} else {
		if objs, err = c.objects(ctx, cl.Class, "", previewRows); err != nil {
			return nil, nil, fmt.Errorf("reading objects of Weaviate collection %s: %w", name, err)
		}
	}

	names := []string{"_id"}
	if cl.multiTenant() {
		names = append(names, "_tenant")
	}
	for _, p := range cl.Properties {
		names = append(names, p.Name)
	}
	rows := make([][]any, 0, len(objs))
	for _, o := range objs {
		row := []any{o.ID}
		if cl.multiTenant() {
			row = append(row, o.Tenant)
		}
		for _, p := range cl.Properties {
			v := o.Properties[p.Name]
			if len(propertyReferences(p)) > 0 {
				v = beacons(v)
			}
			row = append(row, v)
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}

// beacons turns a cross-reference value into the list of beacons it points at.
func beacons(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if b, ok := m["beacon"].(string); ok {
				out = append(out, b)
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

var errNotCollection = errors.New("only collections have a data preview")
