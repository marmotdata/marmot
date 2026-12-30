package seeds

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

// Catalog is what people and other tools add once the business's database is catalogued. Tables, owners and terms are named, and whatever applies it looks up their ids.
type Catalog struct {
	// Source is the pipeline that catalogues the database and answers queries. Its name is also the database's.
	Source struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	} `yaml:"source"`
	Teams []struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	} `yaml:"teams"`
	Terms []struct {
		Name       string `yaml:"name"`
		Definition string `yaml:"definition"`
	} `yaml:"terms"`
	Tables    []Table     `yaml:"tables"`
	Others    []Other     `yaml:"others"`
	Knowledge []Knowledge `yaml:"knowledge"`
}

// Table is what is added to one of the business's tables, whose comments schema.sql already gives.
type Table struct {
	Name string `yaml:"name"`
	// Description is the one people write, shown over the table's comment.
	Description string `yaml:"description"`
	// Owners are team names, or me for whoever asks the questions.
	Owners  []string `yaml:"owners"`
	Tags    []string `yaml:"tags"`
	Terms   []string `yaml:"terms"`
	Columns []struct {
		Name        string   `yaml:"name"`
		Description string   `yaml:"description"`
		Terms       []string `yaml:"terms"`
		PII         bool     `yaml:"pii"`
	} `yaml:"columns"`
}

// Other is something another tool would have catalogued, such as a dashboard. Reads and Feeds name the tables or others its lineage goes to.
type Other struct {
	Name        string   `yaml:"name"`
	Type        string   `yaml:"type"`
	Provider    string   `yaml:"provider"`
	Description string   `yaml:"description"`
	Owners      []string `yaml:"owners"`
	Tags        []string `yaml:"tags"`
	Reads       []string `yaml:"reads"`
	Feeds       []string `yaml:"feeds"`
}

// Knowledge is an entry of the knowledge base, with its text as a page and the tables or others it applies to.
type Knowledge struct {
	Kind        string         `yaml:"kind"`
	Name        string         `yaml:"name"`
	Description string         `yaml:"description"`
	Text        string         `yaml:"text"`
	About       []string       `yaml:"about"`
	Fields      map[string]any `yaml:"fields"`
}

// Me is the owner that stands for whoever asks the questions.
const Me = "me"

var placeholder = regexp.MustCompile(`\{\{\s*([a-z0-9_]+)\s*\}\}`)

// Catalog reads catalog.yaml with each {{name}} filled in from the load's truth, such as {{canary}}. A nil truth leaves them as they are.
func (s *Seed) Catalog(t *Truth) (*Catalog, error) {
	raw := s.catalog
	if t != nil {
		vars := t.Vars()
		var missing []string
		raw = placeholder.ReplaceAllFunc(raw, func(m []byte) []byte {
			name := string(placeholder.FindSubmatch(m)[1])
			v, ok := vars[name]
			if !ok {
				missing = append(missing, name)
			}
			return []byte(v)
		})
		if len(missing) > 0 {
			return nil, fmt.Errorf("seed %s: catalog.yaml names %v, which truth.sql does not give", s.Name, missing)
		}
	}
	var c Catalog
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("seed %s: catalog.yaml: %w", s.Name, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("seed %s: catalog.yaml: %w", s.Name, err)
	}
	return &c, nil
}

// check reports a name that nothing in the file has. That each table is in the database is for whoever loaded it to check.
func (c *Catalog) check() error {
	if c.Source.Name == "" {
		return fmt.Errorf("the source has no name")
	}
	owners, terms, things := []string{Me}, []string{}, []string{}
	for _, t := range c.Teams {
		owners = append(owners, t.Name)
	}
	for _, t := range c.Terms {
		terms = append(terms, t.Name)
	}
	for _, t := range c.Tables {
		things = append(things, t.Name)
	}
	for _, o := range c.Others {
		things = append(things, o.Name)
	}
	known := func(what string, names, among []string) error {
		for _, n := range names {
			if !slices.Contains(among, n) {
				return fmt.Errorf("%s names %q, which the file does not have", what, n)
			}
		}
		return nil
	}
	var errs []error
	for _, t := range c.Tables {
		errs = append(errs, known(t.Name, t.Owners, owners), known(t.Name, t.Terms, terms))
		for _, col := range t.Columns {
			errs = append(errs, known(t.Name+"."+col.Name, col.Terms, terms))
		}
	}
	for _, o := range c.Others {
		errs = append(errs, known(o.Name, o.Owners, owners), known(o.Name, o.Reads, things), known(o.Name, o.Feeds, things))
	}
	for _, k := range c.Knowledge {
		errs = append(errs, known(k.Name, k.About, things))
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
