package iglu

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// schemaVerPattern is SchemaVer, MODEL-REVISION-ADDITION, with no leading zeros and a model of at least 1.
var schemaVerPattern = regexp.MustCompile(`^([1-9][0-9]*)-(0|[1-9][0-9]*)-(0|[1-9][0-9]*)$`)

// vendorPattern and namePattern are the characters Iglu allows in a schema key's vendor and name; a vendor is dot-separated words, so it can never be . or .. in a URL or path.
var (
	vendorPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$`)
	namePattern   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// schemaVer is a parsed SchemaVer version.
type schemaVer struct {
	Model, Revision, Addition int
}

func parseSchemaVer(s string) (schemaVer, error) {
	m := schemaVerPattern.FindStringSubmatch(s)
	if m == nil {
		return schemaVer{}, fmt.Errorf("%q is not a SchemaVer version such as 1-0-0", s)
	}
	model, _ := strconv.Atoi(m[1])
	revision, _ := strconv.Atoi(m[2])
	addition, _ := strconv.Atoi(m[3])
	return schemaVer{model, revision, addition}, nil
}

func (v schemaVer) String() string {
	return fmt.Sprintf("%d-%d-%d", v.Model, v.Revision, v.Addition)
}

// less orders versions oldest first.
func (v schemaVer) less(o schemaVer) bool {
	if v.Model != o.Model {
		return v.Model < o.Model
	}
	if v.Revision != o.Revision {
		return v.Revision < o.Revision
	}
	return v.Addition < o.Addition
}

// schemaKey identifies one version of a schema: iglu:vendor/name/format/version.
type schemaKey struct {
	Vendor, Name, Format string
	Version              schemaVer
}

// parseSchemaKey reads iglu:vendor/name/format/version, with or without the iglu: prefix.
func parseSchemaKey(s string) (schemaKey, error) {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "iglu:"), "/")
	if len(parts) != 4 {
		return schemaKey{}, fmt.Errorf("%q is not a schema key of the form iglu:vendor/name/format/version", s)
	}
	return newSchemaKey(parts[0], parts[1], parts[2], parts[3])
}

func newSchemaKey(vendor, name, format, version string) (schemaKey, error) {
	if !vendorPattern.MatchString(vendor) || !namePattern.MatchString(name) || !namePattern.MatchString(format) {
		return schemaKey{}, fmt.Errorf("%s/%s/%s/%s is not a valid schema key", vendor, name, format, version)
	}
	v, err := parseSchemaVer(version)
	if err != nil {
		return schemaKey{}, err
	}
	return schemaKey{Vendor: vendor, Name: name, Format: format, Version: v}, nil
}

func (k schemaKey) String() string {
	return "iglu:" + k.path()
}

// path is the key as it appears in a repository's URL: vendor/name/format/version.
func (k schemaKey) path() string {
	return k.Vendor + "/" + k.Name + "/" + k.Format + "/" + k.Version.String()
}

// family is the schema the version belongs to: vendor, name and format.
func (k schemaKey) family() schemaFamily {
	return schemaFamily{Vendor: k.Vendor, Name: k.Name, Format: k.Format}
}

// schemaFamily is one schema with all its versions.
type schemaFamily struct {
	Vendor, Name, Format string
}

// filterName is what the config's filter patterns are matched against: vendor/name.
func (f schemaFamily) filterName() string {
	return f.Vendor + "/" + f.Name
}
