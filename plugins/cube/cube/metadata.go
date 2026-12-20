package cube

// CubeFields represents Cube cube metadata fields
// +marmot:metadata
type CubeFields struct {
	CubeName        string         `json:"cube_name" metadata:"cube_name" description:"Cube name in the data model"`
	Title           string         `json:"title" metadata:"title" description:"Title the cube shows in Cube's tools"`
	Public          bool           `json:"public" metadata:"public" description:"Whether the cube is visible to API consumers"`
	FileName        string         `json:"file_name" metadata:"file_name" description:"Data model file the cube is defined in"`
	SQLTable        string         `json:"sql_table" metadata:"sql_table" description:"Table the cube reads, as Cube's generated SQL names it"`
	DataSource      string         `json:"data_source" metadata:"data_source" description:"Cube data source the cube queries"`
	Joins           []string       `json:"joins" metadata:"joins" description:"Cubes this cube joins to"`
	Segments        []string       `json:"segments" metadata:"segments" description:"Segments defined on the cube"`
	Hierarchies     []string       `json:"hierarchies" metadata:"hierarchies" description:"Hierarchies defined on the cube, each with its levels"`
	PreAggregations []string       `json:"pre_aggregations" metadata:"pre_aggregations" description:"Pre-aggregations defined on the cube, each with its type"`
	Meta            map[string]any `json:"meta" metadata:"meta" description:"Custom meta the data model sets on the cube"`
}

// ViewFields represents Cube view metadata fields
// +marmot:metadata
type ViewFields struct {
	ViewName    string         `json:"view_name" metadata:"view_name" description:"View name in the data model"`
	Title       string         `json:"title" metadata:"title" description:"Title the view shows in Cube's tools"`
	Public      bool           `json:"public" metadata:"public" description:"Whether the view is visible to API consumers"`
	FileName    string         `json:"file_name" metadata:"file_name" description:"Data model file the view is defined in"`
	Cubes       []string       `json:"cubes" metadata:"cubes" description:"Cubes the view takes members from"`
	Segments    []string       `json:"segments" metadata:"segments" description:"Segments the view offers"`
	Hierarchies []string       `json:"hierarchies" metadata:"hierarchies" description:"Hierarchies the view offers, each with its levels"`
	Meta        map[string]any `json:"meta" metadata:"meta" description:"Custom meta the data model sets on the view"`
}
