// Package sample puts an invented company into a new Marmot, so there is something real to look at and ask about before anything is connected, and takes every trace of it out again.
package sample

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

var (
	//go:embed tinderlight/schema.sql
	schemaSQL string
	//go:embed tinderlight/data.sql
	dataSQL string
	//go:embed tinderlight/catalog.yaml
	catalogYAML string
)

// Source is the name of the sample's pipeline, which is also what a query names.
const Source = "Tinderlight Cinemas (sample)"

// Question is one that can be asked with a click: its words and the statement that answers it.
type Question struct {
	Ask string `json:"ask" yaml:"ask"`
	SQL string `json:"sql" yaml:"sql"`
} // @name SampleQuestion

// catalog is what people and other tools would have added beside the tables. Owners, terms and tables are named, and whatever loads it looks up their ids.
type catalog struct {
	Teams []struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	} `yaml:"teams"`
	Terms []struct {
		Name       string `yaml:"name"`
		Definition string `yaml:"definition"`
		Owner      string `yaml:"owner"`
	} `yaml:"terms"`
	Tables []struct {
		Name    string   `yaml:"name"`
		Owners  []string `yaml:"owners"`
		Tags    []string `yaml:"tags"`
		Terms   []string `yaml:"terms"`
		Columns []struct {
			Name  string   `yaml:"name"`
			Terms []string `yaml:"terms"`
			PII   bool     `yaml:"pii"`
		} `yaml:"columns"`
	} `yaml:"tables"`
	Others []struct {
		Name        string   `yaml:"name"`
		Type        string   `yaml:"type"`
		Provider    string   `yaml:"provider"`
		Description string   `yaml:"description"`
		Owners      []string `yaml:"owners"`
		Reads       []string `yaml:"reads"`
		Feeds       []string `yaml:"feeds"`
	} `yaml:"others"`
	Knowledge []struct {
		Kind        string         `yaml:"kind"`
		Name        string         `yaml:"name"`
		Description string         `yaml:"description"`
		Owners      []string       `yaml:"owners"`
		About       []string       `yaml:"about"`
		Fields      map[string]any `yaml:"fields"`
		Text        string         `yaml:"text"`
	} `yaml:"knowledge"`
	Questions []Question `yaml:"questions"`
}

// readCatalog reads catalog.yaml as it stands on day, the day the data ends before.
func readCatalog(day time.Time) (*catalog, error) {
	text := strings.NewReplacer(
		"{{power_from}}", day.AddDate(0, 0, -20).Format(time.DateOnly),
		"{{power_to}}", day.AddDate(0, 0, -16).Format(time.DateOnly),
	).Replace(catalogYAML)
	var c catalog
	dec := yaml.NewDecoder(bytes.NewReader([]byte(text)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("the sample's catalog.yaml: %w", err)
	}
	return &c, nil
}

// fill makes the sample's tables in the database conn is signed in to, with six weeks of data that end the day before day.
func fill(ctx context.Context, conn *pgx.Conn, day time.Time) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('sample.day', $1, true)", day.Format(time.DateOnly)); err != nil {
			return err
		}
		if _, err := tx.Conn().PgConn().Exec(ctx, schemaSQL+dataSQL).ReadAll(); err != nil {
			return fmt.Errorf("filling the sample's tables: %w", err)
		}
		return nil
	})
}
