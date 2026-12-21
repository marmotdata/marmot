package datacontract

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// The published JSON schemas, vendored unchanged with their licence; schemas/NOTICE says where each came from.
//
//go:embed schemas/*.json
var schemaFiles embed.FS

// Kinds of document the plugin reads.
const (
	kindContract = "DataContract"
	kindProduct  = "DataProduct"
)

// schemaFor names the schema file a document of a kind and apiVersion is checked against: each ODCS minor release against its own schema, and ODPS 1.0 and 1.1 against the 1.1 schema, which accepts both.
func schemaFor(kind, apiVersion string) (string, error) {
	switch kind {
	case kindContract:
		switch apiVersion {
		case "v3.0.0", "v3.0.1", "v3.0.2":
			return "odcs-json-schema-v3.0.2.json", nil
		case "v3.1.0":
			return "odcs-json-schema-v3.1.0.json", nil
		case "v3.2.0":
			return "odcs-json-schema-v3.2.0.json", nil
		}
		return "", fmt.Errorf("apiVersion %q is not an Open Data Contract Standard version this plugin reads (v3.0.0 to v3.2.0)", apiVersion)
	case kindProduct:
		switch apiVersion {
		case "v1.0.0", "v1.1.0":
			return "odps-json-schema-v1.1.0.json", nil
		}
		return "", fmt.Errorf("apiVersion %q is not an Open Data Product Standard version this plugin reads (v1.0.0 or v1.1.0)", apiVersion)
	}
	return "", fmt.Errorf("kind %q is neither DataContract nor DataProduct", kind)
}

var (
	compileOnce sync.Once
	compiled    map[string]*jsonschema.Schema
	compileErr  error
)

const schemaBase = "urn:marmot:datacontract:"

func schemas() (map[string]*jsonschema.Schema, error) {
	compileOnce.Do(func() {
		entries, err := schemaFiles.ReadDir("schemas")
		if err != nil {
			compileErr = err
			return
		}
		c := jsonschema.NewCompiler()
		var names []string
		for _, e := range entries {
			data, err := schemaFiles.ReadFile("schemas/" + e.Name())
			if err != nil {
				compileErr = err
				return
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
			if err != nil {
				compileErr = fmt.Errorf("reading schema %s: %w", e.Name(), err)
				return
			}
			if err := c.AddResource(schemaBase+e.Name(), doc); err != nil {
				compileErr = fmt.Errorf("loading schema %s: %w", e.Name(), err)
				return
			}
			names = append(names, e.Name())
		}
		compiled = map[string]*jsonschema.Schema{}
		for _, name := range names {
			s, err := c.Compile(schemaBase + name)
			if err != nil {
				compileErr = fmt.Errorf("compiling schema %s: %w", name, err)
				return
			}
			compiled[name] = s
		}
	})
	return compiled, compileErr
}

var printer = message.NewPrinter(language.English)

// validate checks a document against the published schema for its kind and version. The error names the file, the line and the value the schema rejected.
func validate(d *document, kind, apiVersion string) error {
	name, err := schemaFor(kind, apiVersion)
	if err != nil {
		return d.errorf("/apiVersion", "%v", err)
	}
	all, err := schemas()
	if err != nil {
		return err
	}
	err = all[name].Validate(d.value)
	if err == nil {
		return nil
	}
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return fmt.Errorf("%s: %w", d.file, err)
	}
	leaf := deepest(verr)
	pointer := ""
	for _, tok := range leaf.InstanceLocation {
		pointer += "/" + escapePointer(tok)
	}
	where := pointer
	if where == "" {
		where = "the document"
	}
	label := strings.NewReplacer("odcs-json-schema-", "ODCS ", "odps-json-schema-", "ODPS ", ".json", "").Replace(name)
	return d.errorf(pointer, "%s does not match the %s schema: %s", where, label, leaf.ErrorKind.LocalizedString(printer))
}

// deepest is the most specific cause of a validation error: the leaf whose value sits deepest in the document, the first one when several do.
func deepest(e *jsonschema.ValidationError) *jsonschema.ValidationError {
	best := e
	for _, c := range e.Causes {
		if d := deepest(c); len(d.InstanceLocation) > len(best.InstanceLocation) || len(best.Causes) > 0 && len(d.Causes) == 0 && len(d.InstanceLocation) == len(best.InstanceLocation) {
			best = d
		}
	}
	return best
}
