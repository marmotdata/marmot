package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
)

// text is SQL that people wrote, and where.
type text struct {
	where, sql string
	at         time.Time
}

// given reads the SQL of a world: the queries that did not fail, the panels of the dashboards and the reports, but none that still has its macros. Tests of a dbt project are not SQL and are left out. It says which file is not there, and fails without the folder.
func given(dir string) ([]text, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	var out []text
	open := func(name string) ([]byte, error) {
		file, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // The person who runs it names the folder
		if errors.Is(err, os.ErrNotExist) {
			fmt.Printf("%s is not there\n", filepath.Join(dir, name))
			return nil, nil
		}
		return file, err
	}
	log, err := open("query_log.jsonl")
	if err != nil {
		return nil, err
	}
	for n, line := range bytes.Split(log, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		q := struct {
			ID, Text string
			At       time.Time
			OK       *bool
		}{}
		if err := json.Unmarshal(line, &q); err != nil {
			return nil, fmt.Errorf("query_log.jsonl line %d: %w", n+1, err)
		}
		if q.OK == nil || q.Text == "" {
			return nil, fmt.Errorf("query_log.jsonl line %d has no ok or no text", n+1)
		}
		if *q.OK {
			out = append(out, text{"the query " + q.ID, q.Text, q.At})
		}
	}
	boards := []struct {
		Title  string
		Panels []struct{ Title, SQL string }
	}{}
	file, err := open("dashboards.json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(file, &boards); err != nil && file != nil {
		return nil, fmt.Errorf("dashboards.json: %w", err)
	}
	for _, b := range boards {
		for _, p := range b.Panels {
			out = append(out, text{where: "the dashboard " + b.Title, sql: p.SQL})
		}
	}
	file, err = open("reports.sql")
	if err != nil {
		return nil, err
	}
	for _, report := range strings.Split("\n"+string(file), "\n-- file: ")[1:] {
		name, sql, _ := strings.Cut(report, "\n")
		if !strings.Contains(sql, "{{") && !strings.Contains(sql, "{%") {
			out = append(out, text{where: "the report " + name, sql: sql})
		}
	}
	return out, nil
}

// joinsSeen are the joins in a world's SQL, and how many statements could not be read. One that something else ties as well is left out, since its columns alone may not be enough.
func joinsSeen(w world) (seen []joinfinder.Seen, unread int) {
	tables := make([]sqlwitness.Table, len(w.tables))
	for i, t := range w.tables {
		tables[i] = sqlwitness.Table{ID: t.ID, Path: []string{t.Schema, t.Name}}
		for _, c := range t.Columns {
			tables[i].Columns = append(tables[i].Columns, sqlwitness.Column{Name: c.Name, Type: c.Type})
		}
	}
	catalogue := sqlwitness.NewCatalogue(tables)
	for _, t := range w.texts {
		read := catalogue.Read(t.sql, sqlwitness.PostgreSQL, sqlwitness.Place{})
		unread += read.Skipped
		for _, said := range read.Said {
			for _, j := range said.Joins {
				if !j.More {
					seen = append(seen, joinfinder.Seen{A: joinfinder.Side(j.Left), B: joinfinder.Side(j.Right), Converted: j.Converted, Where: t.where, At: t.at})
				}
			}
		}
	}
	return seen, unread
}
