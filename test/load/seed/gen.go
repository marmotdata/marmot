package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
)

// Asset is one generated asset; the server derives its MRN from type, first provider and name.
type Asset struct {
	Name      string
	Type      string
	Provider  string
	Desc      string
	Tags      []string
	Metadata  map[string]any
	Columns   []Column
	Layer     int
	Role      string // normal, hub, ladder, cycle or knowledge
	Terms     []int
	OwnerTeam int // index into teams, or -1
	OwnerUser int // index into users, or -1
}

type Column struct {
	Name string `json:"column_name"`
	Type string `json:"data_type"`
}

// Edge joins two asset indexes; Columns is column lineage for table to table edges.
type Edge struct {
	Source, Target int
	Kind           string // normal, hub, ladder or cycle
	Columns        []ColumnEdge
}

type ColumnEdge struct {
	FromColumns []string `json:"from_columns"`
	ToColumn    string   `json:"to_column"`
	Transform   string   `json:"transform,omitempty"`
}

type Term struct {
	Name   string
	Parent int // -1 for a root
	Depth  int
}

// RunEvent is one run history event on a pipeline-like asset.
type RunEvent struct {
	Asset     int
	RunID     string
	Job       string
	EventType string
	OffsetMin int // minutes before the seed's reference time
}

// LadderNodes records where each diamond ladder sits in the asset list.
type LadderNodes struct {
	Ladder
	Source int
	Sink   int
}

// Catalog is the whole generated catalog; the same seed always produces the same Catalog.
type Catalog struct {
	Scale      Scale
	Seed       uint64
	Assets     []Asset
	Edges      []Edge
	Terms      []Term
	Tags       []string
	Users      []string
	Teams      []string
	RunEvents  []RunEvent
	Hubs       []int
	Ladders    []LadderNodes
	Cycles     [][]int
	Knowledge  []int // asset indexes of knowledge entries
	BigTerm    int   // the term linked to 10% of all assets
	Words      []string
	CommonKeys []string
	RareKeys   []string
}

var words = strings.Fields(`account activity address agent alert allocation analytics api archive asset attribution audit balance basket batch billing booking brand budget campaign cart catalog category channel checkout churn claim click cohort commission contract conversion cost coupon credit customer dashboard delivery demand device discount dispatch domain driver event expense experiment export feature feedback finance forecast fraud fulfilment funnel gift goal inventory invoice journey ledger lead lifetime listing loyalty margin market member merchant metric order partner payment payout pipeline plan policy price product profile promotion purchase quote rate rating receipt refund region renewal return revenue review risk route sale schedule score segment session settlement shipment signup sku snapshot spend staff stock store subscription supplier support survey target tax ticket trade traffic transaction trial usage user vendor visit wallet warehouse web`)

var columnTypes = []string{"integer", "bigint", "text", "varchar", "timestamp", "date", "numeric", "boolean", "jsonb", "uuid"}

// providers is skewed: earlier entries are picked more often.
var providers = []string{"PostgreSQL", "Snowflake", "BigQuery", "Kafka", "MySQL", "S3", "dbt", "Airflow", "Looker", "Tableau", "Redshift", "Databricks"}

var otherTypes = []string{"Bucket", "Pipeline", "Model", "Service", "File", "Job"}

var knowledgeTypes = []string{"Policy", "Decision", "Runbook"}

type gen struct {
	r *rand.Rand
}

func (g *gen) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }

// weighted returns an index drawn with the given relative weights.
func (g *gen) weighted(w []float64) int {
	total := 0.0
	for _, x := range w {
		total += x
	}
	v := g.r.Float64() * total
	for i, x := range w {
		if v < x {
			return i
		}
		v -= x
	}
	return len(w) - 1
}

// zipfIndex draws an index in [0,n) with a Zipf(s) distribution, so index 0 is the most frequent.
func (g *gen) zipf(s float64, n int) func() int {
	z := rand.NewZipf(g.r, s, 1, uint64(n-1))
	return func() int { return int(z.Uint64()) }
}

// styleName joins words in one of four case styles so about a quarter of name characters are upper case overall, as real catalogs have.
func (g *gen) styleName(parts []string) string {
	switch g.weighted([]float64{50, 25, 15, 10}) {
	case 1: // PascalCase
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(strings.ToUpper(p[:1]) + p[1:])
		}
		return b.String()
	case 2: // UPPER_SNAKE
		return strings.ToUpper(strings.Join(parts, "_"))
	case 3: // camelCase
		var b strings.Builder
		for i, p := range parts {
			if i == 0 {
				b.WriteString(p)
			} else {
				b.WriteString(strings.ToUpper(p[:1]) + p[1:])
			}
		}
		return b.String()
	}
	return strings.Join(parts, "_")
}

func (g *gen) columns() []Column {
	// Log-normal around a median of 12, clamped to 5..40.
	n := int(math.Round(math.Exp(math.Log(12) + 0.45*g.r.NormFloat64())))
	n = max(5, min(40, n))
	cols := make([]Column, n)
	seen := map[string]bool{}
	for i := range cols {
		name := g.pick(words) + "_" + g.pick([]string{"id", "at", "name", "amount", "code", "status", "count", "key", "ts", "flag"})
		for seen[name] {
			name = fmt.Sprintf("%s_%d", name, i)
		}
		seen[name] = true
		cols[i] = Column{Name: name, Type: g.pick(columnTypes)}
	}
	return cols
}

// Generate builds the catalog for a scale from a seed. It draws from a single PCG stream in a fixed order, so the same seed and scale always give the same names, shapes and links.
func Generate(sc Scale, seed uint64) *Catalog {
	g := &gen{r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	c := &Catalog{Scale: sc, Seed: seed, Words: words, BigTerm: 0}

	for i := range sc.CommonMetaKey {
		c.CommonKeys = append(c.CommonKeys, []string{"owner", "team", "region", "env", "tier", "domain", "retention", "pii", "sla", "cost_centre", "source_system", "format", "partitioning", "steward", "classification", "lifecycle", "criticality", "freshness", "cluster", "location"}[i%20])
	}
	for i := range sc.RareMetaKey {
		c.RareKeys = append(c.RareKeys, fmt.Sprintf("x_%s_%03d", g.pick(words), i))
	}
	for i := range sc.Tags {
		c.Tags = append(c.Tags, fmt.Sprintf("%s-%d", g.pick(words), i))
	}
	for i := range sc.Users {
		c.Users = append(c.Users, fmt.Sprintf("load_user_%04d", i))
	}
	for i := range sc.Teams {
		c.Teams = append(c.Teams, fmt.Sprintf("Load Team %s %03d", strings.ToUpper(g.pick(words)[:1])+g.pick(words)[1:], i))
	}

	// Glossary: ten roots, every other term under an earlier term no deeper than level 3, so the hierarchy reaches depth 4.
	for i := range sc.Terms {
		t := Term{Name: fmt.Sprintf("%s %s %d", strings.ToUpper(g.pick(words)[:1])+g.pick(words)[1:], g.pick(words), i), Parent: -1, Depth: 1}
		if i >= 10 {
			for {
				p := g.r.IntN(i)
				if c.Terms[p].Depth < 4 {
					t.Parent, t.Depth = p, c.Terms[p].Depth+1
					break
				}
			}
		}
		c.Terms = append(c.Terms, t)
	}

	tagZipf := g.zipf(1.1, len(c.Tags))
	termZipf := g.zipf(1.1, len(c.Terms))
	teamZipf := g.zipf(1.2, len(c.Teams))
	rareZipf := g.zipf(1.05, len(c.RareKeys))

	newAsset := func(role, typ, provider, name string) int {
		a := Asset{Name: name, Type: typ, Provider: provider, Role: role, OwnerTeam: -1, OwnerUser: -1}
		a.Desc = fmt.Sprintf("%s %s for %s %s.", strings.ToLower(typ), strings.ReplaceAll(strings.ToLower(name), "_", " "), g.pick(words), g.pick(words))
		for range g.weighted([]float64{20, 30, 20, 12, 8, 6, 4}) {
			a.Tags = append(a.Tags, c.Tags[tagZipf()])
		}
		a.Tags = dedupe(a.Tags)
		a.Metadata = map[string]any{}
		for range 3 + g.r.IntN(6) {
			k := c.CommonKeys[g.r.IntN(len(c.CommonKeys))]
			a.Metadata[k] = fmt.Sprintf("%s-%s-%d", g.pick(words), g.pick(words), g.r.IntN(50))
		}
		if g.r.Float64() < 0.1 {
			for range 1 + g.r.IntN(2) {
				a.Metadata[c.RareKeys[rareZipf()]] = fmt.Sprintf("%s %s", g.pick(words), g.pick(words))
			}
		}
		if typ == "Table" || typ == "View" {
			a.Columns = g.columns()
		}
		if g.r.Float64() < 0.2 {
			for range 1 + g.r.IntN(3) {
				a.Terms = append(a.Terms, termZipf())
			}
			a.Terms = dedupeInt(a.Terms)
		}
		if g.r.Float64() < 0.3 {
			if g.r.Float64() < 0.7 {
				a.OwnerTeam = teamZipf()
			} else {
				a.OwnerUser = g.r.IntN(len(c.Users))
			}
		}
		c.Assets = append(c.Assets, a)
		return len(c.Assets) - 1
	}
	name := func(prefix string, i int) string {
		n := 2 + g.r.IntN(3)
		parts := make([]string, n)
		for j := range parts {
			parts[j] = g.pick(words)
		}
		return fmt.Sprintf("%s%s_%05d", prefix, g.styleName(parts), i)
	}

	// Special shapes first, so their indexes are stable.
	for h := range sc.Hubs {
		c.Hubs = append(c.Hubs, newAsset("hub", "Table", "Snowflake", fmt.Sprintf("hub_%s_events_%d", g.pick(words), h)))
	}
	for li, l := range sc.Ladders {
		src := newAsset("ladder", "Table", "PostgreSQL", fmt.Sprintf("ladder_d%d_w%d_source", l.Depth, l.Width))
		prev := []int{src}
		for lv := 1; lv <= l.Depth; lv++ {
			var cur []int
			for w := range l.Width {
				cur = append(cur, newAsset("ladder", "Table", "dbt", fmt.Sprintf("ladder_d%d_w%d_l%02d_n%d", l.Depth, l.Width, lv, w)))
			}
			for _, p := range prev {
				for _, q := range cur {
					c.Edges = append(c.Edges, Edge{Source: p, Target: q, Kind: "ladder"})
				}
			}
			prev = cur
		}
		sink := newAsset("ladder", "Dashboard", "Looker", fmt.Sprintf("ladder_d%d_w%d_sink", l.Depth, l.Width))
		for _, p := range prev {
			c.Edges = append(c.Edges, Edge{Source: p, Target: sink, Kind: "ladder"})
		}
		c.Ladders = append(c.Ladders, LadderNodes{Ladder: sc.Ladders[li], Source: src, Sink: sink})
	}
	for ci := range sc.Cycles {
		n := 3 + g.r.IntN(3)
		var ring []int
		for k := range n {
			ring = append(ring, newAsset("cycle", "Table", "Databricks", fmt.Sprintf("cycle_%02d_n%d", ci, k)))
		}
		for k := range ring {
			c.Edges = append(c.Edges, Edge{Source: ring[k], Target: ring[(k+1)%n], Kind: "cycle"})
		}
		c.Cycles = append(c.Cycles, ring)
	}
	for k := range sc.Knowledge / 2 {
		c.Knowledge = append(c.Knowledge, newAsset("knowledge", knowledgeTypes[k%len(knowledgeTypes)], "Marmot", name("kb_", k)))
	}

	// The rest are normal assets with the agreed type mix: 60% Table, 15% View, 10% Topic, 5% Dashboard, 10% other.
	provZipf := g.zipf(1.3, len(providers))
	normalStart := len(c.Assets)
	for i := 0; len(c.Assets) < sc.Assets; i++ {
		var typ, prov string
		switch g.weighted([]float64{60, 15, 10, 5, 10}) {
		case 0:
			typ, prov = "Table", providers[provZipf()]
		case 1:
			typ, prov = "View", providers[provZipf()]
		case 2:
			typ, prov = "Topic", g.pick([]string{"Kafka", "Kafka", "Kafka", "Pub/Sub", "Kinesis"})
		case 3:
			typ, prov = "Dashboard", g.pick([]string{"Looker", "Tableau", "Metabase"})
		default:
			typ, prov = g.pick(otherTypes), providers[provZipf()]
		}
		idx := newAsset("normal", typ, prov, name("", i))
		c.Assets[idx].Layer = g.weighted([]float64{30, 30, 20, 12, 8})
	}

	// One term covers 10% of all assets.
	for i := range c.Assets {
		if g.r.Float64() < 0.1 {
			c.Assets[i].Terms = dedupeInt(append(c.Assets[i].Terms, c.BigTerm))
		}
	}

	// Hubs: each feeds HubFanout distinct normal assets.
	normals := c.Assets[normalStart:]
	for _, h := range c.Hubs {
		seen := map[int]bool{}
		for len(seen) < min(sc.HubFanout, len(normals)) {
			t := normalStart + g.r.IntN(len(normals))
			if !seen[t] {
				seen[t] = true
				c.Edges = append(c.Edges, Edge{Source: h, Target: t, Kind: "hub"})
			}
		}
	}

	// Normal edges: layer i feeds layer i+1 so chains are 1 to 4 deep and acyclic; sources follow Zipf(1.2) over a shuffled order so most assets have one or two edges and a few have thousands.
	byLayer := make([][]int, 5)
	for i := normalStart; i < len(c.Assets); i++ {
		byLayer[c.Assets[i].Layer] = append(byLayer[c.Assets[i].Layer], i)
	}
	var sources []int
	for l := range 4 {
		sources = append(sources, byLayer[l]...)
	}
	g.r.Shuffle(len(sources), func(i, j int) { sources[i], sources[j] = sources[j], sources[i] })
	srcZipf := g.zipf(1.2, len(sources))
	seen := map[[2]int]bool{}
	for n, attempts := 0, 0; n < sc.Edges && attempts < sc.Edges*20; attempts++ {
		s := sources[srcZipf()]
		next := byLayer[c.Assets[s].Layer+1]
		if len(next) == 0 {
			continue
		}
		t := next[g.r.IntN(len(next))]
		if seen[[2]int{s, t}] {
			continue
		}
		seen[[2]int{s, t}] = true
		e := Edge{Source: s, Target: t, Kind: "normal"}
		if sa, ta := c.Assets[s], c.Assets[t]; len(sa.Columns) > 0 && len(ta.Columns) > 0 && g.r.Float64() < 0.2 {
			for k := range 1 + g.r.IntN(min(5, len(ta.Columns))) {
				e.Columns = append(e.Columns, ColumnEdge{FromColumns: []string{sa.Columns[g.r.IntN(len(sa.Columns))].Name}, ToColumn: ta.Columns[k].Name})
			}
		}
		c.Edges = append(c.Edges, e)
		n++
	}

	// Run history lands on pipeline-like assets, Zipf-weighted so a few jobs run very often.
	var jobs []int
	for i := normalStart; i < len(c.Assets); i++ {
		switch c.Assets[i].Type {
		case "Pipeline", "Job", "Model":
			jobs = append(jobs, i)
		}
	}
	if len(jobs) > 0 {
		jobZipf := g.zipf(1.1, len(jobs))
		for i := 0; i < sc.RunHistory; i += 2 {
			a := jobs[jobZipf()]
			runID := fmt.Sprintf("00000000-0000-4000-8000-%012x", uint64(i/2)+seed<<32)
			off := g.r.IntN(60 * 24 * 30)
			end := []string{"COMPLETE", "COMPLETE", "COMPLETE", "COMPLETE", "COMPLETE", "COMPLETE", "COMPLETE", "COMPLETE", "FAIL", "ABORT"}[g.r.IntN(10)]
			c.RunEvents = append(c.RunEvents,
				RunEvent{Asset: a, RunID: runID, Job: c.Assets[a].Name, EventType: "START", OffsetMin: off + 1 + g.r.IntN(30)},
				RunEvent{Asset: a, RunID: runID, Job: c.Assets[a].Name, EventType: end, OffsetMin: off})
		}
	}
	return c
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	out := xs[:0]
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func dedupeInt(xs []int) []int {
	seen := map[int]bool{}
	out := xs[:0]
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
