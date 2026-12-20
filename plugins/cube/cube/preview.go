package cube

import (
	"context"
	"errors"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	previewRows       = 10
	previewDimensions = 5
	previewMeasures   = 3
)

// FetchSampleData previews a cube or view: its first few dimensions and measures, grouped as Cube groups any query, at most ten rows. Public members are used when the cube has any, since Cube refuses queries on members that are not.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	name := previewName(a)
	if name == "" {
		return nil, nil, errors.New("the asset names no cube or view")
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	meta, err := c.meta(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the data model: %w", err)
	}
	cube, ok := findCube(meta, name)
	if !ok {
		return nil, nil, fmt.Errorf("Cube has no cube or view named %s", name)
	}
	dims := pickMembers(cube.Dimensions, previewDimensions)
	measures := pickMembers(cube.Measures, previewMeasures)
	if len(dims)+len(measures) == 0 {
		return nil, nil, fmt.Errorf("%s has no measures or dimensions to preview", name)
	}
	resp, err := c.load(ctx, semanticQuery{Dimensions: dims, Measures: measures, Limit: previewRows})
	if err != nil {
		return nil, nil, err
	}
	members := append(append([]string{}, dims...), measures...)
	cols := make([]string, len(members))
	for i, m := range members {
		cols[i] = shortName(m)
	}
	rows := make([][]any, 0, len(resp.Data))
	for _, r := range resp.Data {
		row := make([]any, len(members))
		for i, m := range members {
			row[i] = r[m]
		}
		rows = append(rows, row)
	}
	return cols, rows, nil
}

func previewName(a *pluginsdk.Asset) string {
	if a == nil {
		return ""
	}
	for _, key := range []string{"cube_name", "view_name"} {
		if v, ok := a.Metadata[key].(string); ok && v != "" {
			return v
		}
	}
	if a.Name != nil {
		return *a.Name
	}
	return ""
}

func findCube(meta *metaResponse, name string) (metaCube, bool) {
	for _, c := range meta.Cubes {
		if c.Name == name {
			return c, true
		}
	}
	return metaCube{}, false
}

// pickMembers takes the first n public members, or the first n of all when none is public.
func pickMembers(members []metaMember, n int) []string {
	var public, all []string
	for _, m := range members {
		all = append(all, m.Name)
		if m.isPublic() {
			public = append(public, m.Name)
		}
	}
	list := public
	if len(list) == 0 {
		list = all
	}
	if len(list) > n {
		list = list[:n]
	}
	return list
}
