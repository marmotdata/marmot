// Command seed fills a Marmot with a synthetic catalog at one of the agreed load scales (S, M or L) through Marmot's public API, then prints how long it took. The same scale and seed always give the same catalog: names, types, tags, metadata, lineage shapes, glossary and links. Server-side ids and timestamps differ between runs.
//
//	GOWORK=off go run . -scale S -seed 1 -out ../.results/catalog-S.json
//
// The target is the e2e suite's env file: -target, else MARMOT_E2E_TARGET, else test/e2e/stack/.stack[-$E2E_STACK_NAME]/env.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type options struct {
	scale       string
	seed        uint64
	target      string
	out         string
	concurrency int
	chunk       int
	edgeChunk   int
	jobRuns     bool
	fixture     string
	only        string
}

type phaseResult struct {
	Name     string  `json:"name"`
	Rows     int     `json:"rows"`
	Seconds  float64 `json:"seconds"`
	RowsPerS float64 `json:"rows_per_s"`
	Errors   int     `json:"errors"`
}

type seeder struct {
	opt  options
	c    *client
	cat  *Catalog
	ref  time.Time
	logf func(string, ...any)

	assetIDs  []string // by asset index
	assetMRNs []string
	userIDs   []string
	teamIDs   []string
	termIDs   []string
	products  []string
	schedules []string
	errSample atomic.Value
}

func main() {
	var o options
	flag.StringVar(&o.scale, "scale", "S", "data scale: S, M or L")
	flag.Uint64Var(&o.seed, "seed", 1, "random seed; the same seed gives the same catalog")
	flag.StringVar(&o.target, "target", "", "env file of the Marmot to seed (default: MARMOT_E2E_TARGET or the e2e stack's env)")
	flag.StringVar(&o.out, "out", "", "write the catalog summary the k6 scenarios read to this JSON file")
	flag.IntVar(&o.concurrency, "concurrency", 4, "concurrent requests")
	flag.IntVar(&o.chunk, "chunk", 500, "assets per ingestion run (one batch per run)")
	flag.IntVar(&o.edgeChunk, "edge-chunk", 1000, "edges per /lineage/batch request")
	flag.BoolVar(&o.jobRuns, "job-runs", false, "also create the scale's pipelines and job runs; needs -fixture")
	flag.StringVar(&o.fixture, "fixture", "", "host:port:user:password of the small Postgres the job-run pipelines read")
	flag.StringVar(&o.only, "only", "", "comma-separated phases to run (default all): users,teams,terms,assets,lineage,owners,termlinks,products,knowledge,jobruns")
	hash := flag.Bool("hash", false, "print a digest of the generated catalog and exit without contacting Marmot; the same scale and seed always print the same digest")
	flag.Parse()

	if *hash {
		sc, err := lookupScale(strings.ToUpper(o.scale))
		if err != nil {
			fmt.Fprintln(os.Stderr, "seed:", err)
			os.Exit(1)
		}
		b, _ := json.Marshal(Generate(sc, o.seed))
		fmt.Printf("%x\n", sha256.Sum256(b))
		return
	}

	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run(o options) error {
	sc, err := lookupScale(strings.ToUpper(o.scale))
	if err != nil {
		return err
	}
	envPath := targetEnvFile(o.target)
	env, err := readEnvFile(envPath)
	if err != nil {
		return fmt.Errorf("reading target %s: %w", envPath, err)
	}
	c, err := newClient(env)
	if err != nil {
		return err
	}
	genStart := time.Now()
	cat := Generate(sc, o.seed)
	s := &seeder{opt: o, c: c, cat: cat, ref: time.Now().UTC().Truncate(time.Hour), logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[seed] "+f+"\n", a...) }}
	s.assetIDs = make([]string, len(cat.Assets))
	s.assetMRNs = make([]string, len(cat.Assets))
	for i, a := range cat.Assets {
		s.assetMRNs[i] = expectedMRN(a)
	}
	s.logf("scale %s seed %d: %d assets, %d edges, %d terms, %d run events (generated in %s) -> %s", sc.Name, o.seed, len(cat.Assets), len(cat.Edges), len(cat.Terms), len(cat.RunEvents), time.Since(genStart).Round(time.Millisecond), c.base)

	phases := []struct {
		name string
		fn   func() (int, int, error)
	}{
		{"users", s.seedUsers},
		{"teams", s.seedTeams},
		{"terms", s.seedTerms},
		{"assets", s.seedAssets},
		{"lineage", s.seedLineage},
		{"ids", s.seedIDs},
		{"owners", s.seedOwners},
		{"termlinks", s.seedTermLinks},
		{"products", s.seedProducts},
		{"knowledge", s.seedKnowledge},
		{"jobruns", s.seedJobRuns},
	}
	want := map[string]bool{}
	for _, p := range strings.Split(o.only, ",") {
		if p = strings.TrimSpace(p); p != "" {
			want[p] = true
		}
	}

	var results []phaseResult
	start := time.Now()
	totalRows, totalErrs := 0, 0
	for _, p := range phases {
		if len(want) > 0 && !want[p.name] {
			continue
		}
		if p.name == "jobruns" && !o.jobRuns {
			continue
		}
		t := time.Now()
		rows, errs, err := p.fn()
		d := time.Since(t).Seconds()
		r := phaseResult{Name: p.name, Rows: rows, Seconds: round(d), RowsPerS: round(float64(rows) / max(d, 1e-9)), Errors: errs}
		results = append(results, r)
		s.logf("%-9s %8d rows in %8.1fs = %8.1f rows/s, %d errors", p.name, rows, d, r.RowsPerS, errs)
		totalRows += rows
		totalErrs += errs
		if err != nil {
			return fmt.Errorf("phase %s: %w", p.name, err)
		}
	}
	wall := time.Since(start).Seconds()
	summary := map[string]any{
		"scale": sc.Name, "seed": o.seed, "target": c.base, "wall_s": round(wall), "rows": totalRows,
		"rows_per_s": round(float64(totalRows) / wall), "errors": totalErrs, "phases": results,
		"concurrency": o.concurrency, "chunk": o.chunk, "finished_at": time.Now().UTC().Format(time.RFC3339),
	}
	if v, ok := s.errSample.Load().(string); ok {
		summary["first_error"] = v
	}
	fmt.Printf("seed wall time %.1fs, %d rows, %.1f rows/s, %d errors\n", wall, totalRows, float64(totalRows)/wall, totalErrs)
	if o.out != "" {
		if err := s.writeCatalog(summary); err != nil {
			return err
		}
	}
	if totalErrs > 0 {
		return fmt.Errorf("%d requests failed; first: %v", totalErrs, summary["first_error"])
	}
	return nil
}

func round(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// parallel runs fn for 0..n-1 on the seeder's worker count and returns how many calls failed.
func (s *seeder) parallel(n int, fn func(i int) error) int {
	var next, failed atomic.Int64
	var wg sync.WaitGroup
	for range max(1, s.opt.concurrency) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				if err := fn(i); err != nil {
					failed.Add(1)
					s.errSample.CompareAndSwap(nil, fmt.Sprintf("%v", err))
				}
			}
		})
	}
	wg.Wait()
	return int(failed.Load())
}

func isConflict(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (ae.Status == http.StatusConflict || (ae.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(ae.Body), "exist")))
}

// listAll pages through a list endpoint whose response holds an array under key and returns name to id.
func (s *seeder) listAll(path, key, nameField string) (map[string]string, error) {
	ids := map[string]string{}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for offset := 0; ; offset += 100 {
		var page map[string]json.RawMessage
		if err := s.c.do(http.MethodGet, fmt.Sprintf("%s%slimit=100&offset=%d", path, sep, offset), nil, &page); err != nil {
			return nil, err
		}
		var items []map[string]any
		if err := json.Unmarshal(page[key], &items); err != nil {
			return nil, fmt.Errorf("%s: no %q array", path, key)
		}
		for _, it := range items {
			n, _ := it[nameField].(string)
			id, _ := it["id"].(string)
			ids[n] = id
		}
		if len(items) < 100 {
			return ids, nil
		}
	}
}

func (s *seeder) seedUsers() (int, int, error) {
	users := s.cat.Users
	s.userIDs = make([]string, len(users))
	errs := s.parallel(len(users), func(i int) error {
		var out struct {
			ID string `json:"id"`
		}
		err := s.c.do(http.MethodPost, "/api/v1/users", map[string]any{
			"username": users[i], "name": "Load User " + users[i][len(users[i])-4:], "password": "load-user-password-1", "role_names": []string{"user"},
		}, &out)
		if err != nil && !isConflict(err) {
			return err
		}
		s.userIDs[i] = out.ID
		return nil
	})
	if err := s.fillMissing(s.userIDs, users, "/api/v1/users", "users", "username"); err != nil {
		return len(users), errs, err
	}
	return len(users), errs, nil
}

func (s *seeder) seedTeams() (int, int, error) {
	teams := s.cat.Teams
	s.teamIDs = make([]string, len(teams))
	errs := s.parallel(len(teams), func(i int) error {
		var out struct {
			ID string `json:"id"`
		}
		err := s.c.do(http.MethodPost, "/api/v1/teams", map[string]any{"name": teams[i], "description": "Synthetic load-test team."}, &out)
		if err != nil && !isConflict(err) {
			return err
		}
		s.teamIDs[i] = out.ID
		return nil
	})
	if err := s.fillMissing(s.teamIDs, teams, "/api/v1/teams", "teams", "name"); err != nil {
		return len(teams), errs, err
	}
	return len(teams), errs, nil
}

// fillMissing looks up ids that a create call did not return because the object already existed from an earlier seed.
func (s *seeder) fillMissing(ids, names []string, path, key, field string) error {
	missing := false
	for _, id := range ids {
		if id == "" {
			missing = true
		}
	}
	if !missing {
		return nil
	}
	all, err := s.listAll(path, key, field)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if id == "" {
			ids[i] = all[names[i]]
		}
	}
	return nil
}

func (s *seeder) seedTerms() (int, int, error) {
	terms := s.cat.Terms
	s.termIDs = make([]string, len(terms))
	errs := 0
	// Parents before children: one depth level at a time.
	for depth := 1; depth <= 4; depth++ {
		var level []int
		for i, t := range terms {
			if t.Depth == depth {
				level = append(level, i)
			}
		}
		errs += s.parallel(len(level), func(k int) error {
			i := level[k]
			t := terms[i]
			body := map[string]any{"name": t.Name, "definition": "Synthetic load-test term " + t.Name + "."}
			if t.Parent >= 0 && s.termIDs[t.Parent] != "" {
				body["parent_term_id"] = s.termIDs[t.Parent]
			}
			var out struct {
				ID string `json:"id"`
			}
			err := s.c.do(http.MethodPost, "/api/v1/glossary/", body, &out)
			if err != nil && !isConflict(err) {
				return err
			}
			s.termIDs[i] = out.ID
			return nil
		})
		names := make([]string, len(terms))
		for i, t := range terms {
			names[i] = t.Name
		}
		if err := s.fillMissingSubset(s.termIDs, names, level); err != nil {
			return len(terms), errs, err
		}
	}
	return len(terms), errs, nil
}

func (s *seeder) fillMissingSubset(ids, names []string, subset []int) error {
	missing := false
	for _, i := range subset {
		if ids[i] == "" {
			missing = true
		}
	}
	if !missing {
		return nil
	}
	all, err := s.listAll("/api/v1/glossary/list", "terms", "name")
	if err != nil {
		return err
	}
	for _, i := range subset {
		if ids[i] == "" {
			ids[i] = all[names[i]]
		}
	}
	return nil
}

// seedAssets sends the assets in runs of opt.chunk, one batch per run under its own pipeline name, because a second batch in the same run marks the first one's assets stale.
func (s *seeder) seedAssets() (int, int, error) {
	a := s.cat.Assets
	eventsByAsset := map[int][]RunEvent{}
	for _, e := range s.cat.RunEvents {
		eventsByAsset[e.Asset] = append(eventsByAsset[e.Asset], e)
	}
	chunks := (len(a) + s.opt.chunk - 1) / s.opt.chunk
	rows := len(a) + len(s.cat.RunEvents)
	errs := s.parallel(chunks, func(ci int) error {
		lo, hi := ci*s.opt.chunk, min(len(a), (ci+1)*s.opt.chunk)
		pipeline := fmt.Sprintf("load-seed-%s-%d-%04d", s.cat.Scale.Name, s.cat.Seed, ci)
		var start struct {
			RunID string `json:"run_id"`
		}
		if err := s.c.do(http.MethodPost, "/api/v1/runs/start", map[string]any{"pipeline_name": pipeline, "source_name": "load-seed", "config": map[string]any{}}, &start); err != nil {
			return err
		}
		var assets, history []map[string]any
		for i := lo; i < hi; i++ {
			assets = append(assets, s.assetPayload(i))
			for _, e := range eventsByAsset[i] {
				history = append(history, map[string]any{
					"asset_mrn": expectedMRN(a[i]), "run_id": e.RunID, "job_namespace": "load-seed", "job_name": e.Job,
					"event_type": e.EventType, "event_time": s.ref.Add(-time.Duration(e.OffsetMin) * time.Minute).Format(time.RFC3339),
				})
			}
		}
		var resp struct {
			Assets []struct {
				Name   string  `json:"name"`
				MRN    string  `json:"mrn"`
				Status string  `json:"status"`
				Error  *string `json:"error"`
			} `json:"assets"`
		}
		body := map[string]any{"assets": assets, "run_history": history, "pipeline_name": pipeline, "source_name": "load-seed", "run_id": start.RunID, "config": map[string]any{}}
		if err := s.c.do(http.MethodPost, "/api/v1/runs/assets/batch", body, &resp); err != nil {
			return err
		}
		byName := map[string]int{}
		for i := lo; i < hi; i++ {
			byName[a[i].Name] = i
		}
		var failed int
		for _, r := range resp.Assets {
			i, ok := byName[r.Name]
			if !ok || (r.Error != nil && *r.Error != "") || r.Status == "failed" {
				failed++
				if r.Error != nil {
					s.errSample.CompareAndSwap(nil, "asset "+r.Name+": "+*r.Error)
				}
				continue
			}
			s.assetMRNs[i] = r.MRN
			// Run history was sent with the MRN the seeder expects; a different server MRN would leave those events unattached.
			if r.MRN != expectedMRN(a[i]) {
				failed++
				s.errSample.CompareAndSwap(nil, fmt.Sprintf("asset %s: server MRN %s, expected %s", r.Name, r.MRN, expectedMRN(a[i])))
			}
		}
		if len(resp.Assets) != hi-lo {
			failed += hi - lo - len(resp.Assets)
		}
		if err := s.c.do(http.MethodPost, "/api/v1/runs/complete", map[string]any{"run_id": start.RunID, "status": "completed"}, nil); err != nil {
			return err
		}
		if failed > 0 {
			return fmt.Errorf("run %s: %d of %d assets failed", pipeline, failed, hi-lo)
		}
		return nil
	})
	return rows, errs, nil
}

// expectedMRN is the MRN the server builds from type, first provider and name when a run sends no MRN of its own.
func expectedMRN(a Asset) string {
	clean := func(x string) string { return strings.NewReplacer("/", "-", " ", "-").Replace(strings.ToLower(x)) }
	return "mrn://asset/" + clean(a.Type) + "/" + clean(a.Provider) + "/" + clean(a.Name)
}

// seedIDs resolves the server id of every asset a later phase or the k6 scenarios address; the batch response carries MRNs but not ids.
func (s *seeder) seedIDs() (int, int, error) {
	need := map[int]bool{}
	for i, a := range s.cat.Assets {
		if a.OwnerTeam >= 0 || a.OwnerUser >= 0 || len(a.Terms) > 0 || a.Role != "normal" {
			need[i] = true
		}
	}
	r := rand.New(rand.NewPCG(s.cat.Seed, 7))
	for p := 0; p < s.cat.Scale.Products; p++ {
		for range 20 + r.IntN(481) {
			need[r.IntN(len(s.cat.Assets))] = true
		}
	}
	for _, i := range s.refIndexes() {
		need[i] = true
	}
	r = rand.New(rand.NewPCG(s.cat.Seed, 11))
	for range s.cat.Knowledge {
		for range 1 + r.IntN(5) {
			need[r.IntN(len(s.cat.Assets))] = true
		}
	}
	idx := make([]int, 0, len(need))
	for i := range need {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	errs := s.parallel(len(idx), func(k int) error {
		i := idx[k]
		mrn := s.assetMRNs[i]
		if mrn == "" {
			mrn = expectedMRN(s.cat.Assets[i])
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := s.c.do(http.MethodGet, "/api/v1/mrn/resolve?mrn="+url.QueryEscape(mrn), nil, &out); err != nil {
			return err
		}
		s.assetIDs[i] = out.ID
		return nil
	})
	return len(idx), errs, nil
}

func (s *seeder) assetPayload(i int) map[string]any {
	a := s.cat.Assets[i]
	p := map[string]any{
		"name": a.Name, "type": a.Type, "providers": []string{a.Provider}, "description": a.Desc,
		"metadata": a.Metadata, "tags": a.Tags,
	}
	if len(a.Columns) > 0 {
		cols, _ := json.Marshal(a.Columns)
		p["schema"] = map[string]any{"columns": string(cols)}
	}
	return p
}

func (s *seeder) seedLineage() (int, int, error) {
	edges := s.cat.Edges
	n := (len(edges) + s.opt.edgeChunk - 1) / s.opt.edgeChunk
	errs := s.parallel(n, func(ci int) error {
		lo, hi := ci*s.opt.edgeChunk, min(len(edges), (ci+1)*s.opt.edgeChunk)
		batch := make([]map[string]any, 0, hi-lo)
		for _, e := range edges[lo:hi] {
			src, dst := s.assetMRNs[e.Source], s.assetMRNs[e.Target]
			if src == "" || dst == "" {
				continue
			}
			m := map[string]any{"source": src, "target": dst, "type": "DIRECT"}
			if len(e.Columns) > 0 {
				m["column_lineage"] = e.Columns
			}
			batch = append(batch, m)
		}
		var res []struct {
			Status string `json:"status"`
		}
		if err := s.c.do(http.MethodPost, "/api/v1/lineage/batch", batch, &res); err != nil {
			return err
		}
		if len(res) != len(batch) {
			return fmt.Errorf("lineage batch %d: %d of %d edges written", ci, len(res), len(batch))
		}
		return nil
	})
	return len(edges), errs, nil
}

func (s *seeder) seedOwners() (int, int, error) {
	var idx []int
	for i, a := range s.cat.Assets {
		if (a.OwnerTeam >= 0 || a.OwnerUser >= 0) && s.assetIDs[i] != "" {
			idx = append(idx, i)
		}
	}
	errs := s.parallel(len(idx), func(k int) error {
		a := s.cat.Assets[idx[k]]
		typ, id := "team", ""
		if a.OwnerTeam >= 0 {
			id = s.teamIDs[a.OwnerTeam]
		} else {
			typ, id = "user", s.userIDs[a.OwnerUser]
		}
		err := s.c.do(http.MethodPost, "/api/v1/assets/owners/?asset_id="+url.QueryEscape(s.assetIDs[idx[k]]), map[string]any{"owner_type": typ, "owner_id": id}, nil)
		if isConflict(err) {
			return nil
		}
		return err
	})
	return len(idx), errs, nil
}

func (s *seeder) seedTermLinks() (int, int, error) {
	var idx []int
	links := 0
	for i, a := range s.cat.Assets {
		if len(a.Terms) > 0 && s.assetIDs[i] != "" {
			idx = append(idx, i)
			links += len(a.Terms)
		}
	}
	errs := s.parallel(len(idx), func(k int) error {
		var ids []string
		for _, t := range s.cat.Assets[idx[k]].Terms {
			if s.termIDs[t] != "" {
				ids = append(ids, s.termIDs[t])
			}
		}
		err := s.c.do(http.MethodPost, "/api/v1/assets/terms/"+s.assetIDs[idx[k]], map[string]any{"term_ids": ids}, nil)
		if isConflict(err) {
			return nil
		}
		return err
	})
	return links, errs, nil
}

// seedProducts creates the data products, each with a deterministic set of 20 to 500 assets.
func (s *seeder) seedProducts() (int, int, error) {
	n := s.cat.Scale.Products
	r := rand.New(rand.NewPCG(s.cat.Seed, 7))
	members := make([][]string, n)
	rows := n
	for p := range n {
		k := 20 + r.IntN(481)
		for range k {
			if id := s.assetIDs[r.IntN(len(s.assetIDs))]; id != "" {
				members[p] = append(members[p], id)
			}
		}
		rows += len(members[p])
	}
	s.products = make([]string, n)
	errs := s.parallel(n, func(p int) error {
		var out struct {
			ID string `json:"id"`
		}
		name := fmt.Sprintf("Load Product %03d %s", p, words[p%len(words)])
		body := map[string]any{"name": name, "description": "Synthetic load-test data product.", "tags": []string{s.cat.Tags[p%len(s.cat.Tags)]}}
		if len(s.teamIDs) > 0 && s.teamIDs[p%len(s.teamIDs)] != "" {
			body["owners"] = []map[string]string{{"id": s.teamIDs[p%len(s.teamIDs)], "type": "team"}}
		}
		if err := s.c.do(http.MethodPost, "/api/v1/products/", body, &out); err != nil {
			if isConflict(err) {
				return nil
			}
			return err
		}
		s.products[p] = out.ID
		return s.c.do(http.MethodPost, "/api/v1/products/assets/"+out.ID, map[string]any{"asset_ids": dedupe(members[p])}, nil)
	})
	return rows, errs, nil
}

// knowledgeStatus picks a status the entry's kind accepts and that needs no extra fields: decisions stay proposed, the rest cycle through active, draft and in review.
func knowledgeStatus(kind string, k int) string {
	if kind == "Decision" {
		return "proposed"
	}
	return []string{"active", "active", "active", "draft", "in_review"}[k%5]
}

// seedKnowledge saves an entry for each knowledge asset, linked to a few assets, and writes as many doc pages on the data products.
func (s *seeder) seedKnowledge() (int, int, error) {
	r := rand.New(rand.NewPCG(s.cat.Seed, 11))
	kb := s.cat.Knowledge
	linksFor := make([][]map[string]string, len(kb))
	for k := range kb {
		for range 1 + r.IntN(5) {
			if id := s.assetIDs[r.IntN(len(s.assetIDs))]; id != "" {
				linksFor[k] = append(linksFor[k], map[string]string{"target_id": id})
			}
		}
	}
	errs := s.parallel(len(kb), func(k int) error {
		id := s.assetIDs[kb[k]]
		if id == "" {
			return fmt.Errorf("knowledge asset %d has no id", kb[k])
		}
		return s.c.do(http.MethodPut, "/api/v1/knowledge/entries/"+id, map[string]any{"status": knowledgeStatus(s.cat.Assets[kb[k]].Type, k), "fields": map[string]any{}, "links": linksFor[k]}, nil)
	})
	pages := s.cat.Scale.Knowledge - len(kb)
	var withProduct []string
	for _, p := range s.products {
		if p != "" {
			withProduct = append(withProduct, p)
		}
	}
	if len(withProduct) > 0 {
		errs += s.parallel(pages, func(k int) error {
			content := fmt.Sprintf("# Page %d\n\nSynthetic load-test page about %s and %s.\n", k, words[k%len(words)], words[(k*7)%len(words)])
			return s.c.do(http.MethodPost, fmt.Sprintf("/api/v1/docs/entity/data_product/%s/pages", withProduct[k%len(withProduct)]), map[string]any{"title": fmt.Sprintf("Load page %04d", k), "content": content}, nil)
		})
	}
	return len(kb) + pages, errs, nil
}

// seedJobRuns creates the scale's pipelines on the postgresql plugin and triggers its job runs: 90% against the small fixture (they succeed), 8% against a closed port (they fail) and 2% cancelled straight after the trigger.
func (s *seeder) seedJobRuns() (int, int, error) {
	parts := strings.SplitN(s.opt.fixture, ":", 4)
	if len(parts) != 4 {
		return 0, 0, fmt.Errorf("-fixture must be host:port:user:password")
	}
	var port int
	fmt.Sscanf(parts[1], "%d", &port)
	n := s.cat.Scale.Pipelines
	s.schedules = make([]string, n)
	failing := max(1, n/10)
	errs := s.parallel(n, func(p int) error {
		cfg := map[string]any{"host": parts[0], "port": port, "user": parts[2], "password": parts[3], "ssl_mode": "disable", "zone": fmt.Sprintf("loadjobs%03d", p)}
		if p < failing {
			cfg["port"] = 1
		}
		var out struct {
			ID string `json:"id"`
		}
		err := s.c.do(http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{"name": fmt.Sprintf("load-jobs-%s-%04d", s.cat.Scale.Name, p), "plugin_id": "postgresql", "config": cfg, "cron_expression": "", "enabled": false}, &out)
		if err != nil {
			return err
		}
		s.schedules[p] = out.ID
		return nil
	})
	if errs > 0 {
		return n, errs, fmt.Errorf("creating pipelines failed")
	}
	runs := s.cat.Scale.JobRuns
	r := rand.New(rand.NewPCG(s.cat.Seed, 13))
	plan := make([]struct {
		sched  int
		cancel bool
	}, runs)
	for i := range plan {
		x := r.Float64()
		switch {
		case x < 0.08:
			plan[i].sched = r.IntN(failing)
		case x < 0.10:
			plan[i].sched = failing + r.IntN(n-failing)
			plan[i].cancel = true
		default:
			plan[i].sched = failing + r.IntN(n-failing)
		}
	}
	// Runs of one pipeline must not overlap, so each worker owns a set of pipelines.
	bySched := map[int][]int{}
	for i, p := range plan {
		bySched[p.sched] = append(bySched[p.sched], i)
	}
	keys := make([]int, 0, len(bySched))
	for k := range bySched {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	errs += s.parallel(len(keys), func(k int) error {
		for _, i := range bySched[keys[k]] {
			var jr struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			if err := s.c.do(http.MethodPost, "/api/v1/ingestion/schedules/"+s.schedules[plan[i].sched]+"/trigger", nil, &jr); err != nil {
				return err
			}
			if plan[i].cancel {
				_ = s.c.do(http.MethodPost, "/api/v1/ingestion/runs/"+jr.ID+"/cancel", nil, nil)
			}
			deadline := time.Now().Add(5 * time.Minute)
			for jr.Status != "succeeded" && jr.Status != "failed" && jr.Status != "cancelled" {
				if time.Now().After(deadline) {
					return fmt.Errorf("job run %s still %s", jr.ID, jr.Status)
				}
				time.Sleep(200 * time.Millisecond)
				if err := s.c.do(http.MethodGet, "/api/v1/ingestion/runs/"+jr.ID, nil, &jr); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return n + runs, errs, nil
}

// writeCatalog writes what the k6 scenarios need to address the seeded catalog: ids of hubs, ladders, cycles and samples, search terms by selectivity, and the seed summary.
func (s *seeder) writeCatalog(summary map[string]any) error {
	cat := s.cat
	r := rand.New(rand.NewPCG(cat.Seed, 17))
	type ref struct {
		ID   string `json:"id"`
		MRN  string `json:"mrn"`
		Name string `json:"name"`
		Type string `json:"type"`
	}
	mk := func(i int) ref {
		return ref{ID: s.idAt(i), MRN: s.mrnAt(i), Name: cat.Assets[i].Name, Type: cat.Assets[i].Type}
	}
	out := map[string]any{"seed": summary, "scale": cat.Scale}
	var hubs, cycles, kb, sample, chainHeads []ref
	for _, h := range cat.Hubs {
		hubs = append(hubs, mk(h))
	}
	for _, c := range cat.Cycles {
		cycles = append(cycles, mk(c[0]))
	}
	for _, k := range cat.Knowledge {
		kb = append(kb, mk(k))
	}
	var ladders []map[string]any
	for _, l := range cat.Ladders {
		ladders = append(ladders, map[string]any{"depth": l.Depth, "width": l.Width, "paths": l.Paths(), "source": mk(l.Source), "sink": mk(l.Sink)})
	}
	sampleIdx, chainIdx := s.refSets()
	for _, i := range sampleIdx {
		sample = append(sample, mk(i))
	}
	for _, i := range chainIdx {
		chainHeads = append(chainHeads, mk(i))
	}
	var selective []string
	for range 200 {
		selective = append(selective, cat.Assets[r.IntN(len(cat.Assets))].Name)
	}
	var terms []map[string]string
	for i := 0; i < len(cat.Terms) && len(terms) < 300; i++ {
		terms = append(terms, map[string]string{"id": s.termAt(i), "name": cat.Terms[i].Name})
	}
	out["hubs"], out["cycles"], out["knowledge"], out["ladders"], out["sample"], out["chain_heads"] = hubs, cycles, kb, ladders, sample, chainHeads
	out["terms"], out["big_term"] = terms, map[string]string{"id": s.termAt(cat.BigTerm), "name": cat.Terms[cat.BigTerm].Name}
	out["search"] = map[string]any{
		"selective": selective,
		"medium":    words,
		"common":    []string{"a", "e", "s", "t", "id", "data", "table", "the"},
	}
	out["tags"] = cat.Tags[:min(50, len(cat.Tags))]
	out["providers"] = providers
	out["types"] = []string{"Table", "View", "Topic", "Dashboard", "Pipeline"}
	out["metadata_keys"] = map[string]any{"common": cat.CommonKeys, "rare": cat.RareKeys[:min(20, len(cat.RareKeys))]}
	out["teams"] = s.teamIDs
	out["products"] = s.products
	if err := os.MkdirAll(filepath.Dir(s.opt.out), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.opt.out, b, 0o644)
}

// refSets returns the deterministic sample of assets and of chain heads (assets with normal downstream edges) the k6 scenarios address.
func (s *seeder) refSets() (sample, chains []int) {
	cat := s.cat
	r := rand.New(rand.NewPCG(cat.Seed, 19))
	for range min(1000, len(cat.Assets)) {
		sample = append(sample, r.IntN(len(cat.Assets)))
	}
	hasEdge := map[int]bool{}
	for _, e := range cat.Edges {
		if e.Kind == "normal" {
			hasEdge[e.Source] = true
		}
	}
	heads := make([]int, 0, len(hasEdge))
	for i := range hasEdge {
		heads = append(heads, i)
	}
	sort.Ints(heads)
	for k := 0; k < len(heads) && len(chains) < 300; k++ {
		chains = append(chains, heads[r.IntN(len(heads))])
	}
	return sample, chains
}

func (s *seeder) refIndexes() []int {
	a, b := s.refSets()
	return append(a, b...)
}

func (s *seeder) idAt(i int) string {
	if i < len(s.assetIDs) {
		return s.assetIDs[i]
	}
	return ""
}

func (s *seeder) mrnAt(i int) string {
	if i < len(s.assetMRNs) {
		return s.assetMRNs[i]
	}
	return ""
}

func (s *seeder) termAt(i int) string {
	if i < len(s.termIDs) {
		return s.termIDs[i]
	}
	return ""
}
