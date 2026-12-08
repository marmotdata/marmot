package main

import "fmt"

// Ladder is a diamond ladder: one source, depth levels of width nodes each with every node joined to every node of the next level, and one sink, so source to sink has width^depth paths.
type Ladder struct {
	Depth int `json:"depth"`
	Width int `json:"width"`
}

// Paths is the number of distinct source to sink paths.
func (l Ladder) Paths() int {
	p := 1
	for range l.Depth {
		p *= l.Width
	}
	return p
}

// Scale holds the sizes of one agreed data scale (marmot-qa state/session1/perf/data-sizes.md).
type Scale struct {
	Name          string   `json:"name"`
	Assets        int      `json:"assets"`
	Edges         int      `json:"edges"`
	Hubs          int      `json:"hubs"`
	HubFanout     int      `json:"hub_fanout"`
	Ladders       []Ladder `json:"ladders"`
	Cycles        int      `json:"cycles"`
	Pipelines     int      `json:"pipelines"`
	JobRuns       int      `json:"job_runs"`
	RunHistory    int      `json:"run_history"`
	Terms         int      `json:"terms"`
	Tags          int      `json:"tags"`
	Users         int      `json:"users"`
	Teams         int      `json:"teams"`
	Products      int      `json:"products"`
	Knowledge     int      `json:"knowledge"`
	CommonMetaKey int      `json:"common_metadata_keys"`
	RareMetaKey   int      `json:"rare_metadata_keys"`
}

var scales = map[string]Scale{
	"S": {
		Name: "S", Assets: 10_000, Edges: 20_000, Hubs: 1, HubFanout: 1_000,
		Ladders: []Ladder{{8, 2}, {10, 2}},
		Cycles:  2, Pipelines: 20, JobRuns: 500, RunHistory: 10_000,
		Terms: 200, Tags: 100, Users: 50, Teams: 10, Products: 10, Knowledge: 100,
		CommonMetaKey: 20, RareMetaKey: 200,
	},
	"M": {
		Name: "M", Assets: 100_000, Edges: 200_000, Hubs: 3, HubFanout: 5_000,
		Ladders: []Ladder{{8, 2}, {12, 2}, {16, 2}, {10, 3}},
		Cycles:  10, Pipelines: 200, JobRuns: 5_000, RunHistory: 100_000,
		Terms: 2_000, Tags: 500, Users: 200, Teams: 30, Products: 100, Knowledge: 1_000,
		CommonMetaKey: 20, RareMetaKey: 200,
	},
	"L": {
		Name: "L", Assets: 500_000, Edges: 1_000_000, Hubs: 5, HubFanout: 20_000,
		Ladders: []Ladder{{8, 2}, {12, 2}, {16, 2}, {10, 3}, {20, 2}},
		Cycles:  50, Pipelines: 1_000, JobRuns: 50_000, RunHistory: 1_000_000,
		Terms: 10_000, Tags: 2_000, Users: 1_000, Teams: 100, Products: 500, Knowledge: 5_000,
		CommonMetaKey: 20, RareMetaKey: 200,
	},
}

func lookupScale(name string) (Scale, error) {
	s, ok := scales[name]
	if !ok {
		return Scale{}, fmt.Errorf("unknown scale %q (want S, M or L)", name)
	}
	return s, nil
}
