// Command seed applies a fixture file to the Bigtable emulator named by BIGTABLE_EMULATOR_HOST. The emulator speaks only gRPC, so the bigtable plugin test seeds through the Go client from this separate module rather than adding gRPC to the e2e module.
package main

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"cloud.google.com/go/bigtable"
)

type policy struct {
	MaxVersions int      `json:"max_versions"`
	MaxAgeHours int      `json:"max_age_hours"`
	Union       []policy `json:"union"`
}

type family struct {
	Name string `json:"name"`
	policy
}

type cell struct {
	Family    string  `json:"family"`
	Qualifier string  `json:"qualifier"`
	Text      *string `json:"text"`
	Int64     *int64  `json:"int64"`
	Hex       *string `json:"hex"`
}

type fixture struct {
	Instance string `json:"instance"`
	Tables   []struct {
		Name     string   `json:"name"`
		Create   bool     `json:"create"`
		Families []family `json:"families"`
		Rows     []struct {
			Key   string `json:"key"`
			Cells []cell `json:"cells"`
		} `json:"rows"`
	} `json:"tables"`
	DeleteTables []string `json:"delete_tables"`
}

func gc(p policy) bigtable.GCPolicy {
	switch {
	case len(p.Union) > 0:
		var children []bigtable.GCPolicy
		for _, c := range p.Union {
			children = append(children, gc(c))
		}
		return bigtable.UnionPolicy(children...)
	case p.MaxVersions > 0:
		return bigtable.MaxVersionsPolicy(p.MaxVersions)
	case p.MaxAgeHours > 0:
		return bigtable.MaxAgePolicy(time.Duration(p.MaxAgeHours) * time.Hour)
	}
	return nil
}

func value(c cell) ([]byte, error) {
	switch {
	case c.Text != nil:
		return []byte(*c.Text), nil
	case c.Int64 != nil:
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, uint64(*c.Int64))
		return b, nil
	case c.Hex != nil:
		return hex.DecodeString(*c.Hex)
	}
	return nil, fmt.Errorf("cell %s:%s has no value", c.Family, c.Qualifier)
}

func run(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := bigtable.NewAdminClient(ctx, "e2e-project", f.Instance)
	if err != nil {
		return err
	}
	defer admin.Close()
	data, err := bigtable.NewClient(ctx, "e2e-project", f.Instance)
	if err != nil {
		return err
	}
	defer data.Close()

	for _, t := range f.Tables {
		if t.Create {
			if err := admin.CreateTable(ctx, t.Name); err != nil {
				return fmt.Errorf("creating %s: %w", t.Name, err)
			}
			for _, fam := range t.Families {
				if p := gc(fam.policy); p != nil {
					err = admin.CreateColumnFamilyWithConfig(ctx, t.Name, fam.Name, bigtable.Family{GCPolicy: p})
				} else {
					err = admin.CreateColumnFamily(ctx, t.Name, fam.Name)
				}
				if err != nil {
					return fmt.Errorf("creating family %s in %s: %w", fam.Name, t.Name, err)
				}
			}
		}
		tbl := data.Open(t.Name)
		for _, r := range t.Rows {
			mut := bigtable.NewMutation()
			for _, c := range r.Cells {
				v, err := value(c)
				if err != nil {
					return err
				}
				// A current timestamp, because a cell stamped at the epoch is older than any max-age GC rule and the emulator collects it.
				mut.Set(c.Family, c.Qualifier, bigtable.Now(), v)
			}
			if err := tbl.Apply(ctx, r.Key, mut); err != nil {
				return fmt.Errorf("writing %s/%s: %w", t.Name, r.Key, err)
			}
		}
	}
	for _, name := range f.DeleteTables {
		if err := admin.DeleteTable(ctx, name); err != nil {
			return fmt.Errorf("deleting %s: %w", name, err)
		}
	}
	return nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed <fixture.json>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
