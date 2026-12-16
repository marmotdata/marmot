//go:build e2e

package core

import (
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// TestAPIAssetsCRUD creates an asset, reads it, updates its summary, tags and metadata, adds and removes a tag on its own, then deletes it and checks it is gone by id and by MRN.
func TestAPIAssetsCRUD(t *testing.T) {
	c := harness.NewClient(t)
	name := uniq("crudqx")
	a := createAsset(t, c, map[string]any{
		"name": name, "type": "Table", "providers": []string{"E2E"}, "description": "first",
		"tags": []string{"e2e-crud"}, "metadata": map[string]any{"layer": "raw"},
	})

	type full struct {
		harness.Asset
		UserDescription *string `json:"user_description"`
	}
	var got full
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+a.ID, nil, http.StatusOK, &got)
	if deref(got.Name) != name || got.Type != "Table" || deref(got.Description) != "first" || !slices.Equal(got.Providers, []string{"E2E"}) {
		t.Errorf("read back name %q type %q description %q providers %v", deref(got.Name), got.Type, deref(got.Description), got.Providers)
	}
	if !slices.Equal(got.Tags, []string{"e2e-crud"}) || got.Metadata["layer"] != "raw" {
		t.Errorf("read back tags %v metadata %v", got.Tags, got.Metadata)
	}

	// A second create with the same name, type and provider names the same MRN, which must be refused rather than duplicated.
	if r := c.Do(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": name, "type": "Table", "providers": []string{"E2E"}}); r.Status != http.StatusConflict {
		t.Errorf("creating a second asset with the same MRN answered %d, want 409: %s", r.Status, r.Body)
	}

	var upd full
	c.JSON(t, http.MethodPut, "/api/v1/assets/"+a.ID, map[string]any{
		"user_description": "written by e2e", "tags": []string{"e2e-crud", "e2e-updated"}, "metadata": map[string]any{"layer": "curated"},
	}, http.StatusOK, &upd)
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+a.ID, nil, http.StatusOK, &got)
	if deref(got.UserDescription) != "written by e2e" {
		t.Errorf("user_description after update = %q", deref(got.UserDescription))
	}
	if deref(got.Description) != "first" {
		t.Errorf("updating the user summary changed the source description to %q", deref(got.Description))
	}
	if tags := sorted(got.Tags); !slices.Equal(tags, []string{"e2e-crud", "e2e-updated"}) {
		t.Errorf("tags after update = %v", tags)
	}
	if got.Metadata["layer"] != "curated" {
		t.Errorf("metadata after update = %v", got.Metadata)
	}

	var tagged harness.Asset
	c.JSON(t, http.MethodPost, "/api/v1/assets/tags/"+a.ID, map[string]any{"tag": "e2e-added"}, http.StatusOK, &tagged)
	c.JSON(t, http.MethodDelete, "/api/v1/assets/tags/"+a.ID, map[string]any{"tag": "e2e-crud"}, http.StatusOK, nil)
	if tags := sorted(c.Asset(t, a.ID).Tags); !slices.Equal(tags, []string{"e2e-added", "e2e-updated"}) {
		t.Errorf("tags after adding e2e-added and removing e2e-crud = %v", tags)
	}

	if r := c.Do(t, http.MethodGet, "/api/v1/assets/00000000-0000-0000-0000-000000000000", nil); r.Status != http.StatusNotFound {
		t.Errorf("reading an unknown asset answered %d, want 404", r.Status)
	}

	c.JSON(t, http.MethodDelete, "/api/v1/assets/"+a.ID, nil, http.StatusNoContent, nil)
	if r := c.Do(t, http.MethodGet, "/api/v1/assets/"+a.ID, nil); r.Status != http.StatusNotFound {
		t.Errorf("deleted asset still answers %d", r.Status)
	}
	if id := c.Resolve(t, *a.MRN); id != "" {
		t.Errorf("deleted asset's MRN still resolves to %s", id)
	}
}

// TestAPISearchFilters makes three assets that share a word and differ in type, provider, tag and owner, then checks each filter returns exactly the ones it should.
func TestAPISearchFilters(t *testing.T) {
	c := harness.NewClient(t)
	word := uniq("filtqx")
	userID, _ := me(t, c)

	table := createAsset(t, c, map[string]any{"name": word + "_orders", "type": "Table", "providers": []string{"PostgreSQL"}, "tags": []string{word + "-gold"}})
	topic := createAsset(t, c, map[string]any{"name": word + "_events", "type": "Topic", "providers": []string{"Kafka"}, "tags": []string{word + "-gold"}})
	dash := createAsset(t, c, map[string]any{"name": word + "_board", "type": "Dashboard", "providers": []string{"Metabase"}})
	c.JSON(t, http.MethodPost, "/api/v1/assets/owners/"+harness.Q("asset_id", dash.ID), map[string]any{"owner_type": "user", "owner_id": userID}, http.StatusCreated, nil)

	all := []string{table.ID, topic.ID, dash.ID}
	cases := []struct {
		name string
		kv   []string
		want []string
	}{
		{"word only", []string{"q", word, "types", "asset"}, all},
		{"asset type", []string{"q", word, "types", "asset", "asset_types", "Topic"}, []string{topic.ID}},
		{"two asset types", []string{"q", word, "types", "asset", "asset_types", "Table,Dashboard"}, []string{table.ID, dash.ID}},
		{"provider", []string{"q", word, "types", "asset", "providers", "PostgreSQL"}, []string{table.ID}},
		{"tag", []string{"q", word, "types", "asset", "tags", word + "-gold"}, []string{table.ID, topic.ID}},
		{"owner", []string{"q", word, "types", "asset", "owner", userID}, []string{dash.ID}},
		{"type and provider that never meet", []string{"q", word, "types", "asset", "asset_types", "Topic", "providers", "PostgreSQL"}, nil},
		{"glossary only", []string{"q", word, "types", "glossary"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sorted(ids(search(t, c, append(tc.kv, "limit", "50")...)))
			want := sorted(append([]string(nil), tc.want...))
			if !slices.Equal(got, want) {
				t.Errorf("search %v returned %v, want %v", tc.kv, got, want)
			}
		})
	}

	if r := c.Do(t, http.MethodGet, "/api/v1/search"+harness.Q("q", word, "sort", "sideways"), nil); r.Status != http.StatusBadRequest {
		t.Errorf("an unknown sort answered %d, want 400", r.Status)
	}
}

// TestAPILineage links three assets with one direct edge and a batch of two (one repeated), reads the graph from the middle, then deletes the direct edge and checks only it goes.
func TestAPILineage(t *testing.T) {
	c := harness.NewClient(t)
	word := uniq("lineqx")
	src := createAsset(t, c, map[string]any{"name": word + "_src", "type": "Table", "providers": []string{"E2E"}})
	mid := createAsset(t, c, map[string]any{"name": word + "_mid", "type": "Table", "providers": []string{"E2E"}})
	dst := createAsset(t, c, map[string]any{"name": word + "_dst", "type": "Dashboard", "providers": []string{"E2E"}})
	other := createAsset(t, c, map[string]any{"name": word + "_other", "type": "Topic", "providers": []string{"E2E"}})

	var direct struct {
		ID     string `json:"id"`
		Source string `json:"source"`
		Target string `json:"target"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/lineage/direct", map[string]any{"source": *src.MRN, "target": *mid.MRN, "type": "DIRECT"}, http.StatusOK, &direct)
	if direct.ID == "" || direct.Source != *src.MRN || direct.Target != *mid.MRN {
		t.Fatalf("direct edge came back as %+v", direct)
	}

	var batch []struct {
		Edge struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"edge"`
		Status string `json:"status"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/lineage/batch", []map[string]any{
		{"source": *mid.MRN, "target": *dst.MRN, "type": "DIRECT"},
		{"source": *mid.MRN, "target": *other.MRN, "type": "DIRECT"},
		{"source": *mid.MRN, "target": *dst.MRN, "type": "DIRECT"},
		{"source": *src.MRN, "target": *mid.MRN, "type": "DIRECT"},
	}, http.StatusOK, &batch)
	var statuses []string
	for _, b := range batch {
		statuses = append(statuses, b.Status)
	}
	if want := []string{"created", "created", "duplicate", "existing"}; !slices.Equal(statuses, want) {
		t.Errorf("batch statuses = %v, want %v", statuses, want)
	}

	want := map[string]bool{*src.MRN + ">" + *mid.MRN: true, *mid.MRN + ">" + *dst.MRN: true, *mid.MRN + ">" + *other.MRN: true}
	assertEdges(t, c, mid.ID, want)

	c.JSON(t, http.MethodDelete, "/api/v1/lineage/direct/"+direct.ID, nil, http.StatusOK, nil)
	delete(want, *src.MRN+">"+*mid.MRN)
	assertEdges(t, c, mid.ID, want)
}

func assertEdges(t *testing.T, c *harness.Client, assetID string, want map[string]bool) {
	t.Helper()
	l := c.Lineage(t, assetID, 2)
	got := map[string]bool{}
	for _, e := range l.Edges {
		got[e.Source+">"+e.Target] = true
	}
	for k := range want {
		if !got[k] {
			t.Errorf("lineage of %s is missing edge %s; has %v", assetID, k, got)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("lineage of %s has unexpected edge %s", assetID, k)
		}
	}
}

// TestAPIGlossary creates a parent and child term, links the child to an asset, finds it by search, updates its definition, then unlinks and deletes both.
func TestAPIGlossary(t *testing.T) {
	c := harness.NewClient(t)
	word := uniq("glossqx")
	type term struct {
		ID           string  `json:"id"`
		Name         string  `json:"name"`
		Definition   string  `json:"definition"`
		ParentTermID *string `json:"parent_term_id"`
		Owners       []struct {
			ID string `json:"id"`
		} `json:"owners"`
	}
	var parent, child term
	c.JSON(t, http.MethodPost, "/api/v1/glossary/", map[string]any{"name": word + " revenue", "definition": "Money received."}, http.StatusCreated, &parent)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/glossary/"+parent.ID, nil) })
	c.JSON(t, http.MethodPost, "/api/v1/glossary/", map[string]any{"name": word + " net revenue", "definition": "Revenue after refunds.", "parent_term_id": parent.ID}, http.StatusCreated, &child)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/glossary/"+child.ID, nil) })
	if child.ParentTermID == nil || *child.ParentTermID != parent.ID {
		t.Errorf("child's parent_term_id = %v, want %s", child.ParentTermID, parent.ID)
	}
	userID, _ := me(t, c)
	if len(child.Owners) != 1 || child.Owners[0].ID != userID {
		t.Errorf("a new term's owners = %+v, want only its creator %s", child.Owners, userID)
	}

	// A second term with a taken name is accepted and given a suffixed MRN (migration 83), although the swagger still lists a 409 for it; that conflict is recorded in the QA log, not asserted here.

	var children struct {
		Children []term `json:"children"`
		Total    int    `json:"total"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/glossary/children/"+parent.ID, nil, http.StatusOK, &children)
	if children.Total != 1 || len(children.Children) != 1 || children.Children[0].ID != child.ID {
		t.Errorf("children of the parent = %+v, want only %s", children, child.ID)
	}

	if got := ids(search(t, c, "q", word+" net", "types", "glossary", "limit", "20")); !slices.Contains(got, child.ID) {
		t.Errorf("glossary search for %q did not find the child term: %v", word+" net", got)
	}

	a := createAsset(t, c, map[string]any{"name": word + "_fact_sales", "type": "Table", "providers": []string{"E2E"}})
	c.JSON(t, http.MethodPost, "/api/v1/assets/terms/"+a.ID, map[string]any{"term_ids": []string{child.ID}}, http.StatusOK, nil)
	var linked []struct {
		TermID string `json:"term_id"`
		Source string `json:"source"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/terms/"+a.ID, nil, http.StatusOK, &linked)
	if len(linked) != 1 || linked[0].TermID != child.ID || linked[0].Source != "user" {
		t.Errorf("asset's terms = %+v, want only %s from user", linked, child.ID)
	}
	var byTerm struct {
		Assets []struct {
			ID string `json:"id"`
		} `json:"assets"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/by-glossary-term/"+child.ID, nil, http.StatusOK, &byTerm)
	if len(byTerm.Assets) != 1 || byTerm.Assets[0].ID != a.ID {
		t.Errorf("assets of the term = %+v, want only %s", byTerm.Assets, a.ID)
	}

	var updated term
	c.JSON(t, http.MethodPut, "/api/v1/glossary/"+child.ID, map[string]any{"definition": "Revenue after refunds and discounts."}, http.StatusOK, &updated)
	var reread term
	c.JSON(t, http.MethodGet, "/api/v1/glossary/"+child.ID, nil, http.StatusOK, &reread)
	if reread.Definition != "Revenue after refunds and discounts." || reread.Name != word+" net revenue" {
		t.Errorf("term after update: name %q definition %q", reread.Name, reread.Definition)
	}

	c.JSON(t, http.MethodDelete, "/api/v1/assets/terms/"+a.ID, map[string]any{"term_id": child.ID}, http.StatusOK, nil)
	c.JSON(t, http.MethodGet, "/api/v1/assets/terms/"+a.ID, nil, http.StatusOK, &linked)
	if len(linked) != 0 {
		t.Errorf("asset still has terms after unlinking: %+v", linked)
	}

	c.JSON(t, http.MethodDelete, "/api/v1/glossary/"+child.ID, nil, http.StatusOK, nil)
	if r := c.Do(t, http.MethodGet, "/api/v1/glossary/"+child.ID, nil); r.Status != http.StatusNotFound {
		t.Errorf("deleted term still answers %d", r.Status)
	}
}

// TestAPITeamsAndOwners creates a team, adds the caller as a member, makes the team and the caller owners of an asset, checks both read back and filter search, then removes the team as owner and deletes it.
func TestAPITeamsAndOwners(t *testing.T) {
	c := harness.NewClient(t)
	word := uniq("teamqx")
	userID, username := me(t, c)

	var team struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		MRN  string `json:"mrn"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/teams", map[string]any{"name": word, "description": "e2e team"}, http.StatusCreated, &team)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/teams/"+team.ID, nil) })
	if team.ID == "" || team.Name != word {
		t.Fatalf("team came back as %+v", team)
	}
	if r := c.Do(t, http.MethodPost, "/api/v1/teams", map[string]any{"name": word}); r.Status != http.StatusConflict {
		t.Errorf("creating a team with a taken name answered %d, want 409", r.Status)
	}

	c.JSON(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/members", map[string]any{"user_id": userID, "role": "member"}, http.StatusCreated, nil)
	var members struct {
		Members []struct {
			UserID   string `json:"user_id"`
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"members"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/teams/"+team.ID+"/members", nil, http.StatusOK, &members)
	if len(members.Members) != 1 || members.Members[0].UserID != userID || members.Members[0].Username != username || members.Members[0].Role != "member" {
		t.Errorf("team members = %+v, want only %s as member", members.Members, username)
	}

	a := createAsset(t, c, map[string]any{"name": word + "_owned", "type": "Table", "providers": []string{"E2E"}})
	for _, o := range []map[string]any{{"owner_type": "team", "owner_id": team.ID}, {"owner_type": "user", "owner_id": userID}} {
		c.JSON(t, http.MethodPost, "/api/v1/assets/owners/"+harness.Q("asset_id", a.ID), o, http.StatusCreated, nil)
	}
	type owner struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	var owners struct {
		Owners []owner `json:"owners"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/owners/"+harness.Q("asset_id", a.ID), nil, http.StatusOK, &owners)
	got := map[owner]bool{}
	for _, o := range owners.Owners {
		got[owner{o.Type, o.ID}] = true
	}
	if len(owners.Owners) != 2 || !got[owner{"team", team.ID}] || !got[owner{"user", userID}] {
		t.Errorf("asset owners = %+v, want the team and the caller", owners.Owners)
	}
	if res := ids(search(t, c, "q", word, "types", "asset", "owner", team.ID)); !slices.Equal(res, []string{a.ID}) {
		t.Errorf("search by team owner returned %v, want [%s]", res, a.ID)
	}

	c.JSON(t, http.MethodDelete, "/api/v1/assets/owners/"+harness.Q("asset_id", a.ID, "owner_type", "team", "owner_id", team.ID), nil, http.StatusOK, nil)
	c.JSON(t, http.MethodGet, "/api/v1/assets/owners/"+harness.Q("asset_id", a.ID), nil, http.StatusOK, &owners)
	if len(owners.Owners) != 1 || owners.Owners[0].ID != userID {
		t.Errorf("after removing the team, owners = %+v, want only the caller", owners.Owners)
	}
	if res := ids(search(t, c, "q", word, "types", "asset", "owner", team.ID)); len(res) != 0 {
		t.Errorf("search by the removed team owner still returns %v", res)
	}

	c.JSON(t, http.MethodDelete, "/api/v1/teams/"+team.ID, nil, http.StatusOK, nil)
	if r := c.Do(t, http.MethodGet, "/api/v1/teams/"+team.ID, nil); r.Status != http.StatusNotFound {
		t.Errorf("deleted team still answers %d", r.Status)
	}
}

// TestAPIRunIngest drives a pipeline run the way the CLI and plugins do: start, one batch of two assets with an edge and a run-history event, complete. It checks what landed, the run's entities and history, that a second run with the same batch changes nothing, and that a third run without one asset removes it and its edge.
func TestAPIRunIngest(t *testing.T) {
	c := harness.NewClient(t)
	word := uniq("runqx")
	pipeline, source := word+"-pipeline", "e2e"
	tableMRN := "mrn://asset/table/e2e/" + word + "_orders"
	topicMRN := "mrn://asset/topic/e2e/" + word + "_events"
	eventTime := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

	type batchResp struct {
		Assets  []batchAsset `json:"assets"`
		Lineage []struct {
			Status string `json:"status"`
		} `json:"lineage"`
		StaleEntitiesRemoved []string `json:"stale_entities_removed"`
	}
	run := func(withTopic bool) (string, batchResp) {
		t.Helper()
		var started struct {
			ID    string `json:"id"`
			RunID string `json:"run_id"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/runs/start", map[string]any{"pipeline_name": pipeline, "source_name": source, "config": map[string]any{}}, http.StatusOK, &started)
		if started.RunID == "" || started.ID == "" {
			t.Fatalf("run start returned %+v", started)
		}
		assets := []map[string]any{{"name": word + "_orders", "mrn": tableMRN, "type": "Table", "providers": []string{"E2E"}, "description": "orders", "schema": map[string]any{"id": "bigint"}}}
		var lin []map[string]any
		if withTopic {
			assets = append(assets, map[string]any{"name": word + "_events", "mrn": topicMRN, "type": "Topic", "providers": []string{"E2E"}})
			lin = []map[string]any{{"source": tableMRN, "target": topicMRN, "type": "DIRECT"}}
		}
		var resp batchResp
		c.JSON(t, http.MethodPost, "/api/v1/runs/assets/batch", map[string]any{
			"pipeline_name": pipeline, "source_name": source, "run_id": started.RunID, "assets": assets, "lineage": lin,
			"run_history": []map[string]any{{"asset_mrn": tableMRN, "run_id": word + "-job-1", "job_namespace": "e2e", "job_name": word + "_load", "event_type": "COMPLETE", "event_time": eventTime}},
		}, http.StatusOK, &resp)
		c.JSON(t, http.MethodPost, "/api/v1/runs/complete", map[string]any{"run_id": started.RunID, "status": "completed", "summary": map[string]any{"total_entities": len(assets)}}, http.StatusOK, nil)
		return started.ID, resp
	}
	t.Cleanup(func() {
		for _, m := range []string{tableMRN, topicMRN} {
			if id := c.Resolve(t, m); id != "" {
				c.Do(t, http.MethodDelete, "/api/v1/assets/"+id, nil)
			}
		}
	})

	firstID, first := run(true)
	if got := assetStatuses(first.Assets); !slices.Equal(got, []string{tableMRN + "=created", topicMRN + "=created"}) {
		t.Errorf("first run asset statuses = %v", got)
	}
	if len(first.Lineage) != 1 || first.Lineage[0].Status != "created" {
		t.Errorf("first run lineage = %+v, want one created edge", first.Lineage)
	}
	tbl := c.AssetByMRN(t, tableMRN)
	if tbl == nil || c.AssetByMRN(t, topicMRN) == nil {
		t.Fatalf("after the first run the assets are not in the catalog")
	}
	if deref(tbl.Description) != "orders" || tbl.Schema["id"] != "bigint" {
		t.Errorf("ingested table has description %q schema %v", deref(tbl.Description), tbl.Schema)
	}
	assertEdges(t, c, tbl.ID, map[string]bool{tableMRN + ">" + topicMRN: true})

	var entities struct {
		Entities []struct {
			EntityType string `json:"entity_type"`
			EntityMRN  string `json:"entity_mrn"`
			Status     string `json:"status"`
		} `json:"entities"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/runs/"+firstID+"/entities", nil, http.StatusOK, &entities)
	var ents []string
	for _, e := range entities.Entities {
		ents = append(ents, e.EntityType+":"+e.Status+":"+e.EntityMRN)
	}
	sort.Strings(ents)
	wantEnts := []string{"asset:created:" + tableMRN, "asset:created:" + topicMRN, "lineage:created:lineage:direct:" + tableMRN + " -> " + topicMRN}
	if !slices.Equal(ents, wantEnts) {
		t.Errorf("first run entities = %v, want %v", ents, wantEnts)
	}

	var history struct {
		RunHistory []struct {
			RunID     string    `json:"run_id"`
			JobName   string    `json:"job_name"`
			Status    string    `json:"status"`
			EventTime time.Time `json:"event_time"`
		} `json:"run_history"`
		Total int `json:"total"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/run-history/"+tbl.ID, nil, http.StatusOK, &history)
	if history.Total != 1 || len(history.RunHistory) != 1 || history.RunHistory[0].RunID != word+"-job-1" || history.RunHistory[0].JobName != word+"_load" || history.RunHistory[0].Status != "COMPLETE" || !history.RunHistory[0].EventTime.Equal(eventTime) {
		t.Errorf("run history = %+v", history)
	}
	var full struct {
		HasRunHistory bool `json:"has_run_history"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+tbl.ID, nil, http.StatusOK, &full)
	if !full.HasRunHistory {
		t.Error("asset with a run event says has_run_history false")
	}

	var runs struct {
		Runs []struct {
			ID           string `json:"id"`
			PipelineName string `json:"pipeline_name"`
			Status       string `json:"status"`
		} `json:"runs"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/runs"+harness.Q("pipelines", pipeline, "limit", "10"), nil, http.StatusOK, &runs)
	found := false
	for _, r := range runs.Runs {
		if r.ID == firstID {
			found = r.Status == "completed" && r.PipelineName == pipeline
		}
	}
	if !found {
		t.Errorf("run %s is not listed as completed for %s: %+v", firstID, pipeline, runs.Runs)
	}

	_, second := run(true)
	if got := assetStatuses(second.Assets); !slices.Equal(got, []string{tableMRN + "=unchanged", topicMRN + "=unchanged"}) {
		t.Errorf("second identical run asset statuses = %v", got)
	}
	if len(second.StaleEntitiesRemoved) != 0 {
		t.Errorf("second identical run removed %v", second.StaleEntitiesRemoved)
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/run-history/"+tbl.ID, nil, http.StatusOK, &history)
	if history.Total != 1 {
		t.Errorf("replaying the same run event made %d history rows, want 1", history.Total)
	}

	_, third := run(false)
	if !slices.Equal(third.StaleEntitiesRemoved, []string{topicMRN}) {
		t.Errorf("third run without the topic removed %v, want [%s]", third.StaleEntitiesRemoved, topicMRN)
	}
	if id := c.Resolve(t, topicMRN); id != "" {
		t.Errorf("topic the pipeline no longer reports is still in the catalog as %s", id)
	}
	assertEdges(t, c, tbl.ID, map[string]bool{})
}

type batchAsset struct {
	MRN    string `json:"mrn"`
	Status string `json:"status"`
}

func assetStatuses(in []batchAsset) []string {
	out := make([]string, 0, len(in))
	for _, a := range in {
		out = append(out, a.MRN+"="+a.Status)
	}
	sort.Strings(out)
	return out
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
