//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// client calls Marmot's API, as a person or a tool that fills a catalog would.
type client struct{ base, token string }

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s: %s", method, path, res.Status, bytes.TrimSpace(b))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// firstSignIn sets the first admin's password, which starts as admin and must change, and returns an API key that lasts a day.
func (c *client) firstSignIn(ctx context.Context, username, password string) (string, error) {
	signIn := func(with string) error {
		var r struct {
			AccessToken string `json:"access_token"`
		}
		err := c.do(ctx, "POST", "/api/v1/users/login", map[string]string{"username": username, "password": with}, &r)
		c.token = r.AccessToken
		return err
	}
	if err := signIn("admin"); err != nil {
		return "", err
	}
	if err := c.do(ctx, "POST", "/api/v1/users/update-password", map[string]string{"new_password": password}, nil); err != nil {
		return "", err
	}
	if err := signIn(password); err != nil {
		return "", err
	}
	var key struct {
		Key string `json:"key"`
	}
	err := c.do(ctx, "POST", "/api/v1/users/apikeys", map[string]any{"name": "evals", "expires_in_days": 1}, &key)
	return key.Key, err
}

type object map[string]any

type asset struct {
	ID   string `json:"id"`
	MRN  string `json:"mrn"`
	Type string `json:"type"`
}

// catalogue runs the business's pipeline and then adds what its catalog.yaml holds. It returns the pipeline's id.
func (c *client) catalogue(ctx context.Context, cat *seeds.Catalog, readerDSN string) (string, error) {
	pipeline, err := c.ingest(ctx, cat, readerDSN)
	if err != nil {
		return "", err
	}
	var me struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, "GET", "/api/v1/users/me", nil, &me); err != nil {
		return "", err
	}
	owners := map[string]object{seeds.Me: {"owner_type": "user", "owner_id": me.ID}}
	for _, t := range cat.Teams {
		id, err := c.create(ctx, "/api/v1/teams", object{"name": t.Name, "description": t.Description})
		if err != nil {
			return "", err
		}
		owners[t.Name] = object{"owner_type": "team", "owner_id": id}
	}
	terms := map[string]string{}
	for _, t := range cat.Terms {
		if terms[t.Name], err = c.create(ctx, "/api/v1/glossary/", object{"name": t.Name, "definition": t.Definition}); err != nil {
			return "", err
		}
	}
	idsOf := func(names []string) []string {
		var ids []string
		for _, n := range names {
			ids = append(ids, terms[n])
		}
		return ids
	}

	things := map[string]asset{}
	for _, t := range cat.Tables {
		a, err := c.table(ctx, cat.Source.Name, t.Name)
		if err != nil {
			return "", err
		}
		things[t.Name] = a
		if t.Description != "" {
			if err := c.do(ctx, "PUT", "/api/v1/assets/"+a.ID, object{"user_description": t.Description}, nil); err != nil {
				return "", err
			}
		}
		if err := c.own(ctx, a, t.Owners, owners); err != nil {
			return "", err
		}
		for _, tag := range t.Tags {
			if err := c.do(ctx, "POST", "/api/v1/assets/tags/"+a.ID, object{"tag": tag}, nil); err != nil {
				return "", err
			}
		}
		if len(t.Terms) > 0 {
			if err := c.do(ctx, "POST", "/api/v1/assets/terms/"+a.ID, object{"term_ids": idsOf(t.Terms)}, nil); err != nil {
				return "", err
			}
		}
		for _, col := range t.Columns {
			mark := object{"path": col.Name, "schema": "columns"}
			if col.Description != "" {
				mark["description"] = col.Description
			}
			if col.PII {
				mark["pii"] = true
			}
			if len(col.Terms) > 0 {
				mark["glossary_term_ids"] = idsOf(col.Terms)
			}
			if err := c.do(ctx, "PUT", "/api/v1/assets/field-annotations/"+a.ID, mark, nil); err != nil {
				return "", err
			}
		}
	}
	for _, o := range cat.Others {
		var a asset
		if err := c.do(ctx, "POST", "/api/v1/assets/", object{"name": o.Name, "type": o.Type, "providers": []string{o.Provider}, "description": o.Description, "tags": o.Tags}, &a); err != nil {
			return "", err
		}
		things[o.Name] = a
		if err := c.own(ctx, a, o.Owners, owners); err != nil {
			return "", err
		}
	}
	for _, o := range cat.Others {
		for _, from := range o.Reads {
			if err := c.feed(ctx, things[from], things[o.Name]); err != nil {
				return "", err
			}
		}
		for _, to := range o.Feeds {
			if err := c.feed(ctx, things[o.Name], things[to]); err != nil {
				return "", err
			}
		}
	}
	return pipeline, c.know(ctx, cat, things)
}

// ingest makes the pipeline, runs it once and waits for it.
func (c *client) ingest(ctx context.Context, cat *seeds.Catalog, readerDSN string) (string, error) {
	db, err := pgx.ParseConfig(readerDSN)
	if err != nil {
		return "", err
	}
	pipeline, err := c.create(ctx, "/api/v1/ingestion/schedules", object{
		"name": cat.Source.Name, "plugin_id": "postgresql", "description": cat.Source.Description, "cron_expression": "", "enabled": true, "queryable": true,
		"config": object{"host": db.Host, "port": db.Port, "user": db.User, "password": db.Password, "ssl_mode": "disable"},
	})
	if err != nil {
		return "", err
	}
	run, err := c.create(ctx, "/api/v1/ingestion/schedules/"+pipeline+"/trigger", nil)
	if err != nil {
		return "", err
	}
	return pipeline, wait(ctx, 2*time.Minute, "the run of "+cat.Source.Name, func() error {
		var r struct {
			Status string `json:"status"`
			Error  string `json:"error_message"`
		}
		if err := c.do(ctx, "GET", "/api/v1/ingestion/runs/"+run, nil, &r); err != nil {
			return err
		}
		switch r.Status {
		case "succeeded":
			return nil
		case "failed", "cancelled":
			return fmt.Errorf("%w: %s %s", errStopped, r.Status, r.Error)
		}
		return fmt.Errorf("it is %s", r.Status)
	})
}

// today asks the business's database for the day through Marmot, which shows that the source answers queries and on which day a model would think it is.
func (c *client) today(ctx context.Context, source string) (string, error) {
	var r struct {
		Rows [][]string `json:"rows"`
	}
	if err := c.do(ctx, "POST", "/api/v1/query/run", object{"source": source, "statement": "SELECT current_date::text AS today"}, &r); err != nil {
		return "", err
	}
	if len(r.Rows) != 1 || len(r.Rows[0]) != 1 {
		return "", fmt.Errorf("asking %s for the day gave %v", source, r.Rows)
	}
	return r.Rows[0][0], nil
}

// create posts something new and returns its id.
func (c *client) create(ctx context.Context, path string, in object) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, "POST", path, in, &r); err != nil {
		return "", err
	}
	if r.ID == "" {
		return "", fmt.Errorf("POST %s gave no id", path)
	}
	return r.ID, nil
}

// table finds one of the business's tables, which the pipeline has catalogued.
func (c *client) table(ctx context.Context, database, name string) (asset, error) {
	var r struct {
		Assets []asset `json:"assets"`
	}
	if err := c.do(ctx, "GET", "/api/v1/assets/search?limit=50&q="+url.QueryEscape(name), nil, &r); err != nil {
		return asset{}, err
	}
	i := slices.IndexFunc(r.Assets, func(a asset) bool { return a.Type == "Table" && strings.HasSuffix(a.MRN, "/"+database+".public."+name) })
	if i < 0 {
		return asset{}, fmt.Errorf("the pipeline did not catalogue the table %s", name)
	}
	return r.Assets[i], nil
}

func (c *client) own(ctx context.Context, a asset, names []string, owners map[string]object) error {
	for _, n := range names {
		if err := c.do(ctx, "POST", "/api/v1/assets/owners/?asset_id="+url.QueryEscape(a.ID), owners[n], nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *client) feed(ctx context.Context, from, to asset) error {
	return c.do(ctx, "POST", "/api/v1/lineage/direct", object{"source": from.MRN, "target": to.MRN, "type": "DIRECT"}, nil)
}

// kind is a kind of knowledge entry.
type kind struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	DefaultStatus string `json:"default_status"`
}

// know writes the knowledge entries: an asset of the kind's type, its links and its text as a page.
func (c *client) know(ctx context.Context, cat *seeds.Catalog, things map[string]asset) error {
	var kinds struct {
		Kinds []kind `json:"kinds"`
	}
	if err := c.do(ctx, "GET", "/api/v1/knowledge/kinds", nil, &kinds); err != nil {
		return err
	}
	for _, k := range cat.Knowledge {
		i := slices.IndexFunc(kinds.Kinds, func(kind kind) bool { return kind.ID == k.Kind })
		if i < 0 {
			return fmt.Errorf("%s: there is no kind of knowledge named %s", k.Name, k.Kind)
		}
		var a asset
		if err := c.do(ctx, "POST", "/api/v1/assets/", object{"name": k.Name, "type": kinds.Kinds[i].Type, "providers": []string{"Marmot"}, "user_description": k.Description}, &a); err != nil {
			return err
		}
		links := []object{}
		for _, about := range k.About {
			links = append(links, object{"relation": "applies_to", "target_id": things[about].ID})
		}
		if err := c.do(ctx, "PUT", "/api/v1/knowledge/entries/"+a.ID, object{"status": kinds.Kinds[i].DefaultStatus, "fields": k.Fields, "links": links}, nil); err != nil {
			return err
		}
		if err := c.do(ctx, "POST", "/api/v1/docs/entity/asset/pages?entity_id="+url.QueryEscape(a.MRN), object{"title": k.Name, "content": k.Text}, nil); err != nil {
			return err
		}
	}
	return nil
}
