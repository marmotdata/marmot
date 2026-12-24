package plugin

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/crypto"
)

// respell are ways of writing a name that a plugin reads as the same setting; JSON also takes ſ for s and the Kelvin sign for k.
var respell = map[string]func(string) string{
	"upper":   strings.ToUpper,
	"title":   func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
	"unicode": strings.NewReplacer("s", "ſ", "k", "\u212a").Replace,
}

// respelled returns a config with every name in it written by spell.
func respelled(value any, spell func(string) string) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, nested := range v {
			out[spell(key)] = respelled(nested, spell)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = respelled(v[i], spell)
		}
		return out
	}
	return value
}

// Every secret setting of every plugin is masked, encrypted, restored and redacted however its name is written.
func TestEveryPluginsSecretsInAnyLetterCase(t *testing.T) {
	enc := newTestEncryptor(t)
	const secret = "correct horse battery"
	specs := pluginSpecs(t)
	require.Greater(t, len(specs), 100, "plugins with secret settings")
	for id, spec := range specs {
		paths := extractSensitiveFieldsFromSpec(spec, "")
		plain := map[string]any{"unrelated": "x"}
		for _, path := range paths {
			setAt(plain, spec, strings.Split(path, "."), secret)
		}
		for how, spell := range respell {
			t.Run(id+"/"+how, func(t *testing.T) {
				config := respelled(plain, spell).(map[string]any)
				want := len(StringLeaves(config)) - 1

				masked := MaskSensitiveFieldsFromSpec(config, spec)
				assert.NotContains(t, fmt.Sprint(masked), secret)
				assert.Len(t, SecretValues(config, spec), want)
				values, ordinary := credentials(config, spec)
				assert.Len(t, slices.DeleteFunc(append(values, ordinary...), func(v string) bool { return v == "" }), want)

				stored := respelled(config, strings.Clone).(map[string]any)
				require.NoError(t, EncryptConfig(stored, spec, enc))
				assert.NotContains(t, fmt.Sprint(stored), secret)
				require.NoError(t, DecryptConfig(stored, spec, enc))
				assert.Equal(t, config, stored)

				incoming := respelled(map[string]any(masked), strings.Clone).(map[string]any)
				require.NoError(t, RestoreMaskedFieldsFromSpec(incoming, stored, spec))
				assert.Equal(t, config, incoming)
			})
		}
	}
}

// A pipeline saved as it was read back is never asked for its secrets again, whichever of its groups are missing, empty, blank or filled in; only a group that goes from missing to empty, or back, is a change.
func TestSavingAnyPluginUnchangedNeverAsksForItsSecrets(t *testing.T) {
	groups := 0
	for id, spec := range pluginSpecs(t) {
		secrets := map[string]any{}
		for _, path := range extractSensitiveFieldsFromSpec(spec, "") {
			setAt(secrets, spec, strings.Split(path, "."), "stored")
		}
		save := func(edit func(map[string]any), stored map[string]any) error {
			config := map[string]any(MaskSensitiveFieldsFromSpec(stored, spec))
			edit(config)
			return RestoreMaskedFieldsFromSpec(config, stored, spec)
		}
		unchanged := func(map[string]any) {}
		filled := filledIn(spec)
		require.NoError(t, save(unchanged, secrets), "%s: secrets alone", id)
		require.NoError(t, save(unchanged, filled), "%s: everything filled in", id)

		for _, field := range spec {
			if !isGroup(field) || slices.Contains(sharedConfigKeys, field.Name) {
				continue
			}
			groups++
			blank := map[string]any{}
			for _, nested := range field.Fields {
				blank[nested.Name] = ""
			}
			shapes := map[string]any{"empty": map[string]any{}, "blank": blank, "null": nil, "filled in": filled[field.Name], "secrets alone": secrets[field.Name]}
			for shape, group := range shapes {
				for _, base := range []map[string]any{secrets, filled} {
					stored := maps.Clone(base)
					stored[field.Name] = group
					require.NoError(t, save(unchanged, stored), "%s: %s %s", id, field.Name, shape)
				}
			}
			missing := maps.Clone(secrets)
			delete(missing, field.Name)
			require.NoError(t, save(unchanged, missing), "%s: no %s", id, field.Name)
			if len(StringLeaves(missing)) > 0 {
				require.Error(t, save(func(c map[string]any) { c[field.Name] = map[string]any{} }, missing), "%s: %s added empty", id, field.Name)
				empty := maps.Clone(missing)
				empty[field.Name] = map[string]any{}
				require.Error(t, save(func(c map[string]any) { delete(c, field.Name) }, empty), "%s: empty %s removed", id, field.Name)
			}
		}
	}
	require.Greater(t, groups, 50, "groups of settings")
}

// filledIn returns a config with a value for every setting in fields.
func filledIn(fields []pluginsdk.ConfigField) map[string]any {
	config := map[string]any{}
	for _, field := range fields {
		var value any = "x"
		if len(field.Fields) > 0 {
			value = filledIn(field.Fields)
			if field.IsArray {
				value = []any{value}
			}
		}
		config[field.Name] = value
	}
	return config
}

func TestAMaskUnderOneSpellingIsRestoredFromAnother(t *testing.T) {
	previous := map[string]any{"host": "db", "Password": "hunter2"}
	config := map[string]any{"host": "db", "password": SensitiveMask}
	require.NoError(t, RestoreMaskedFieldsFromSpec(config, previous, nestedSpec))
	assert.Equal(t, "hunter2", config["password"])

	moved := map[string]any{"host": "db", "Host": "elsewhere", "password": SensitiveMask}
	var reentry *SecretReentryError
	require.ErrorAs(t, RestoreMaskedFieldsFromSpec(moved, previous, nestedSpec), &reentry)

	blanked := map[string]any{"host": "db", "hoſt": "", "password": SensitiveMask}
	require.ErrorAs(t, RestoreMaskedFieldsFromSpec(blanked, previous, nestedSpec), &reentry)
}

// Releases up to 0.16 stored such a secret in the clear, and the pipeline keeps running until it is saved again.
func TestAPlainSecretUnderAnotherSpellingIsStillRead(t *testing.T) {
	enc := newTestEncryptor(t)
	looksEncrypted := strings.Repeat("abcd", 16)
	require.True(t, crypto.LooksEncrypted(looksEncrypted))
	stored := func() map[string]any {
		return map[string]any{"PASSWORD": looksEncrypted, "Authentication": map[string]any{"password": "hunter3"}}
	}
	config := stored()
	changed, err := EncryptPlaintextFields(config, nestedSpec, enc)
	require.NoError(t, err)
	assert.False(t, changed)
	require.NoError(t, DecryptConfig(config, nestedSpec, enc))
	assert.Equal(t, stored(), config)

	require.NoError(t, EncryptConfig(config, nestedSpec, enc))
	assert.True(t, crypto.LooksEncrypted(config["PASSWORD"].(string)))
	assert.True(t, crypto.LooksEncrypted(config["Authentication"].(map[string]any)["password"].(string)))
}

// setAt puts value at a path, inside one object where the spec has a list of them.
func setAt(config map[string]any, spec []pluginsdk.ConfigField, path []string, value string) {
	if len(path) == 1 {
		if _, taken := config[path[0]]; !taken {
			config[path[0]] = value
		}
		return
	}
	field := spec[slices.IndexFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == path[0] })]
	var child map[string]any
	switch next := config[path[0]].(type) {
	case map[string]any:
		child = next
	case []any:
		child = next[0].(map[string]any)
	case nil:
		child = map[string]any{}
		config[path[0]] = child
		if field.IsArray {
			config[path[0]] = []any{child}
		}
	default:
		return // The whole object is secret and already set.
	}
	setAt(child, field.Fields, path[1:], value)
}

// pluginSpecs reads the settings of every plugin with a secret one from its source, because the plugins are modules of their own that this one cannot import.
func pluginSpecs(t *testing.T) map[string][]pluginsdk.ConfigField {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/marmotdata/plugin-sdk").Output()
	require.NoError(t, err)
	sdk := strings.TrimSpace(string(out))
	specs := map[string][]pluginsdk.ConfigField{}
	entries, err := os.ReadDir("../../plugins")
	require.NoError(t, err)
	for _, entry := range entries {
		dir := filepath.Join("../../plugins", entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			continue
		}
		types := structTypes{own: parseStructs(t, dir), sdk: parseStructs(t, sdk)}
		spec := types.fields(types.own["Config"], types.own)
		tagged := false
		for name, st := range types.own {
			for _, f := range st.Fields.List {
				if tagOf(f).Get("sensitive") != "true" {
					continue
				}
				tagged = true
				key, _, _ := strings.Cut(tagOf(f).Get("json"), ",")
				assert.True(t, slices.ContainsFunc(extractSensitiveFieldsFromSpec(spec, ""), func(p string) bool {
					return p == key || strings.HasSuffix(p, "."+key)
				}), "%s: the secret %s.%s was not found in the spec read from the source", entry.Name(), name, key)
			}
		}
		if tagged || len(extractSensitiveFieldsFromSpec(spec, "")) > 0 {
			specs[entry.Name()] = spec
		}
	}
	return specs
}

type structTypes struct{ own, sdk map[string]*ast.StructType }

func parseStructs(t *testing.T, root string) map[string]*ast.StructType {
	t.Helper()
	structs := map[string]*ast.StructType{}
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "testdata") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if spec, ok := n.(*ast.TypeSpec); ok {
				if st, ok := spec.Type.(*ast.StructType); ok {
					structs[spec.Name.Name] = st
				}
			}
			return true
		})
		return nil
	}))
	return structs
}

func tagOf(f *ast.Field) reflect.StructTag {
	if f.Tag == nil {
		return ""
	}
	tag, _ := strconv.Unquote(f.Tag.Value)
	return reflect.StructTag(tag)
}

func (s structTypes) fields(st *ast.StructType, in map[string]*ast.StructType) []pluginsdk.ConfigField {
	if st == nil {
		return nil
	}
	var fields []pluginsdk.ConfigField
	for _, f := range st.Fields.List {
		tag := tagOf(f)
		name, options, _ := strings.Cut(tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		nested, from, list := s.structOf(f.Type, in)
		if len(f.Names) == 0 && name == "" || strings.Contains(options, "inline") {
			fields = append(fields, s.fields(nested, from)...)
			continue
		}
		field := pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeString, Sensitive: tag.Get("sensitive") == "true"}
		if def, ok := tag.Lookup("default"); ok {
			field.Default = def
		}
		if nested != nil {
			field.Type, field.IsArray, field.Fields = pluginsdk.FieldTypeObject, list, s.fields(nested, from)
		}
		if name != "" {
			fields = append(fields, field)
		}
	}
	return fields
}

// structOf finds the struct behind a field's type, where it is declared and whether the field is a list of them.
func (s structTypes) structOf(expr ast.Expr, in map[string]*ast.StructType) (*ast.StructType, map[string]*ast.StructType, bool) {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return s.structOf(e.X, in)
	case *ast.ArrayType:
		st, from, _ := s.structOf(e.Elt, in)
		return st, from, true
	case *ast.StructType:
		return e, in, false
	case *ast.Ident:
		return in[e.Name], in, false
	case *ast.SelectorExpr:
		if st := s.sdk[e.Sel.Name]; st != nil {
			return st, s.sdk, false
		}
		return s.own[e.Sel.Name], s.own, false
	}
	return nil, nil, false
}
