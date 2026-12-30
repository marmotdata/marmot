package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const SensitiveMask = "********"

func (r RawPluginConfig) MaskSensitiveFields(configStruct interface{}) RawPluginConfig {
	if r == nil {
		return nil
	}

	result := RawPluginConfig(withoutMisread(r))

	sensitiveFields := extractSensitiveFields(configStruct)

	for _, fieldPath := range sensitiveFields {
		maskFieldInMap(result, fieldPath)
	}

	return result
}

func maskFieldInMap(m map[string]interface{}, path string) {
	visitPath(m, path, true, func(parent map[string]interface{}, key string, _ bool) {
		if value, ok := parent[key]; ok {
			parent[key], _ = transformSecret(asText(value), func(string) (string, error) { return SensitiveMask, nil })
		}
	})
}

// asText turns the numbers and booleans of a secret into text, because a plugin reads a password written as a number as text all the same.
func asText(value interface{}) interface{} {
	switch v := value.(type) {
	case nil, string:
		return v
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, nested := range v {
			out[key] = asText(nested)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, nested := range v {
			out[i] = asText(nested)
		}
		return out
	}
	if kind := reflect.TypeOf(value).Kind(); kind >= reflect.Bool && kind <= reflect.Float64 {
		return fmt.Sprint(value)
	}
	return value
}

func extractSensitiveFields(v interface{}) []string {
	var fields []string
	extractSensitiveFieldsRecursive(reflect.TypeOf(v), "", &fields)
	return fields
}

func extractSensitiveFieldsRecursive(t reflect.Type, prefix string, fields *[]string) {
	if t == nil {
		return
	}

	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if t.Kind() != reflect.Struct {
		return
	}

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)

		jsonTag := field.Tag.Get("json")
		if jsonTag == "" || jsonTag == "-" {
			continue
		}

		jsonName := strings.Split(jsonTag, ",")[0]
		fullPath := jsonName
		if prefix != "" {
			fullPath = prefix + jsonName
		}

		if _, hasSensitive := field.Tag.Lookup("sensitive"); hasSensitive {
			*fields = append(*fields, fullPath)
		}

		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if fieldType.Kind() == reflect.Slice {
			fieldType = fieldType.Elem()
		}
		if fieldType.Kind() == reflect.Struct {
			extractSensitiveFieldsRecursive(fieldType, fullPath+".", fields)
		}
	}
}

// MaskSensitiveFieldsFromSpec masks sensitive fields in a config map using the ConfigSpec
func MaskSensitiveFieldsFromSpec(config RawPluginConfig, configSpec []pluginsdk.ConfigField) RawPluginConfig {
	if config == nil {
		return nil
	}

	result := RawPluginConfig(withoutMisread(config))

	sensitiveFields := extractSensitiveFieldsFromSpec(configSpec, "")

	for _, fieldPath := range sensitiveFields {
		maskFieldInMap(result, fieldPath)
	}

	return result
}

// MaskConfigForPlugin masks the sensitive fields of a config for the plugin with this ID, returning nil when the plugin is not loaded, since without its spec there is no telling which fields are secret
func MaskConfigForPlugin(pluginID string, config RawPluginConfig) RawPluginConfig {
	if config == nil {
		return nil
	}
	entry, err := GetRegistry().Get(pluginID)
	if err != nil {
		return nil
	}
	return MaskSensitiveFieldsFromSpec(config, entry.Meta.ConfigSpec)
}

// sharedConfigKeys are the pluginsdk.BaseConfig settings every plugin carries: they shape what is catalogued, not how the source is reached.
var sharedConfigKeys = []string{"tags", "external_links", "filter"}

// SharedConfigFields keeps only the settings every plugin shares, leaving out the plugin's own fields, such as hosts, ports, accounts and databases, that describe how to reach the source
func SharedConfigFields(config RawPluginConfig) RawPluginConfig {
	if config == nil {
		return nil
	}
	config = withoutMisread(config)
	result := make(RawPluginConfig)
	for _, key := range sharedConfigKeys {
		if value, ok := config[key]; ok {
			result[key] = value
		}
	}
	return result
}

// SecretReentryError is returned for a config that keeps a stored secret as SensitiveMask while changing how the source is reached, and names the secrets to enter again by label in Fields and by dotted path in Paths
type SecretReentryError struct {
	Fields []string
	Paths  []string
}

func (e *SecretReentryError) Error() string {
	return fmt.Sprintf("Enter %s again, because saved credentials are only reused while the connection settings stay the same", joinLabels(e.Fields))
}

// RestoreMaskedFieldsFromSpec swaps sensitive fields still holding SensitiveMask for their value in previous, so a config read back from the API can be saved without wiping its secrets; masked fields with no previous value are removed. A sensitive map or list is restored entry by entry, and the objects of a list are matched to previous by position. A stored secret is only restored while every other setting of the plugin's own matches previous, since otherwise whoever edits the config could send the secret somewhere new, so a changed config still holding the mask returns a *SecretReentryError and is left as it was
func RestoreMaskedFieldsFromSpec(config, previous map[string]interface{}, configSpec []pluginsdk.ConfigField) error {
	return RestoreMaskedFieldsBeside(config, previous, configSpec, nil)
}

// RestoreMaskedFieldsBeside is RestoreMaskedFieldsFromSpec for someone who may also change the settings at the paths in free, such as ToolListSettings, and keep the stored secrets.
func RestoreMaskedFieldsBeside(config, previous map[string]interface{}, configSpec []pluginsdk.ConfigField, free []string) error {
	sensitive := extractSensitiveFieldsFromSpec(configSpec, "")

	var apply []func()
	var restoredPaths []string
	for _, path := range sensitive {
		visitPathPair(config, previous, path, func(parent map[string]interface{}, key string, prevValue interface{}, hasPrev bool) {
			value := parent[key]
			restored, didRestore, keep := restoreMasked(value, prevValue, hasPrev)
			if !keep {
				apply = append(apply, func() { delete(parent, key) })
				return
			}
			if didRestore {
				apply = append(apply, func() { parent[key] = restored })
				if !slices.Contains(restoredPaths, path) {
					restoredPaths = append(restoredPaths, path)
				}
			} else if containsMask(value) {
				apply = append(apply, func() { parent[key] = restored })
			}
		})
	}

	if len(restoredPaths) > 0 && !sameConnection(config, previous, configSpec, sensitive, free) {
		labels := make([]string, 0, len(restoredPaths))
		for _, path := range restoredPaths {
			labels = append(labels, fieldLabel(configSpec, path))
		}
		return &SecretReentryError{Fields: labels, Paths: restoredPaths}
	}

	for _, change := range apply {
		change()
	}
	return nil
}

// restoreMasked returns value with each SensitiveMask in it, whether the value itself or an entry of a sensitive map or list, swapped for what previous holds in the same place, and masks previous has nothing for left out; it reports whether anything came from previous and whether value is kept at all
func restoreMasked(value, previous interface{}, hasPrevious bool) (interface{}, bool, bool) {
	switch v := value.(type) {
	case string:
		if v != SensitiveMask {
			return v, false, true
		}
		if !hasPrevious {
			return nil, false, false
		}
		return previous, true, true
	case map[string]interface{}:
		prevMap, _ := previous.(map[string]interface{})
		out := make(map[string]interface{}, len(v))
		restoredAny := false
		for key, nested := range v {
			prevNested, ok := prevMap[key]
			restored, didRestore, keep := restoreMasked(nested, prevNested, ok)
			if keep {
				out[key] = restored
			}
			restoredAny = restoredAny || didRestore
		}
		return out, restoredAny, true
	case []interface{}:
		prevList, _ := previous.([]interface{})
		out := make([]interface{}, 0, len(v))
		restoredAny := false
		for i, nested := range v {
			var prevNested interface{}
			if i < len(prevList) {
				prevNested = prevList[i]
			}
			restored, didRestore, keep := restoreMasked(nested, prevNested, i < len(prevList))
			if keep {
				out = append(out, restored)
			}
			restoredAny = restoredAny || didRestore
		}
		return out, restoredAny, true
	}
	return value, false, true
}

// HasMaskedValue reports whether a config holds SensitiveMask in place of any stored secret.
func HasMaskedValue(config map[string]interface{}) bool {
	return containsMask(config)
}

// containsMask reports whether value is SensitiveMask or holds it in a map or list
func containsMask(value interface{}) bool {
	switch v := value.(type) {
	case string:
		return v == SensitiveMask
	case map[string]interface{}:
		for _, nested := range v {
			if containsMask(nested) {
				return true
			}
		}
	case []interface{}:
		for _, nested := range v {
			if containsMask(nested) {
				return true
			}
		}
	}
	return false
}

// sameConnection reports whether two configs agree on every setting except their secrets and the settings every plugin shares, compared as JSON values. A plugin's settings for its tools count as well: most only limit what tools may touch, but one can name where the secret is sent, as Zendesk's help center brand does, and nothing in the spec tells the two apart, so only the exact paths in free are left out
func sameConnection(config, previous map[string]interface{}, configSpec []pluginsdk.ConfigField, sensitive, free []string) bool {
	a, errA := connectionSettings(config, configSpec, sensitive, free)
	b, errB := connectionSettings(previous, configSpec, sensitive, free)
	return errA == nil && errB == nil && reflect.DeepEqual(a, b)
}

// connectionSettings copies a config through JSON without its secrets or shared settings, filling absent settings with their default and dropping empty values, so a setting the edit form fills in with what the plugin assumes anyway does not count as a change; an empty list counts as the default of a list setting, since the form sends one for every list it shows. Each list in free holds the same whatever it held, so that only the rest is compared
func connectionSettings(config map[string]interface{}, configSpec []pluginsdk.ConfigField, sensitive, free []string) (map[string]interface{}, error) {
	var settings map[string]interface{}
	if err := jsonCopy(config, &settings); err != nil {
		return nil, err
	}
	if settings == nil {
		settings = map[string]interface{}{}
	}
	for _, key := range sharedConfigKeys {
		delete(settings, key)
	}
	if spelledTwice(settings, configSpec) {
		return nil, errors.New("a setting is given twice")
	}
	for _, path := range sensitive {
		visitPath(settings, path, false, func(parent map[string]interface{}, key string, _ bool) {
			delete(parent, key)
		})
	}
	for _, path := range free {
		levelList(settings, path)
	}
	if err := fillDefaults(settings, configSpec); err != nil {
		return nil, err
	}
	pruneEmpty(settings, configSpec)
	return settings, nil
}

// levelList gives the list at group.name one fixed entry, in a group of its own when settings has none: without the list the group could look empty, whose defaults are not filled in.
func levelList(settings map[string]interface{}, path string) {
	group, name, _ := strings.Cut(path, ".")
	if keys := SettingKeys(settings, group); len(keys) > 0 {
		group = keys[0]
	}
	nested, ok := settings[group].(map[string]interface{})
	if !ok {
		if settings[group] != nil {
			return
		}
		nested = map[string]interface{}{}
		settings[group] = nested
	}
	for _, key := range SettingKeys(nested, name) {
		delete(nested, key)
	}
	nested[name] = []interface{}{"*"}
}

// spelledTwice reports whether any setting other than a secret is given under two spellings, of which a plugin reads only one, so a config cannot be told apart from another by looking at it.
func spelledTwice(settings map[string]interface{}, fields []pluginsdk.ConfigField) bool {
	for _, field := range fields {
		keys := SettingKeys(settings, field.Name)
		if len(keys) > 1 && !field.Sensitive {
			return true
		}
		for _, key := range keys {
			nested, isList := settings[key].([]interface{})
			if !isList {
				nested = []interface{}{settings[key]}
			}
			for _, item := range nested {
				if object, ok := item.(map[string]interface{}); ok && spelledTwice(object, field.Fields) {
					return true
				}
			}
		}
	}
	return false
}

// SettingsFingerprint is the setting under which a run of the CLI sends Fingerprint of its config, for a server that has not loaded the plugin and so stores nothing else of it.
const SettingsFingerprint = "settings_fingerprint"

// notAboutReading are the groups of settings that say who reads a source or what tools may do, not what a run reads.
var notAboutReading = []string{"Authentication", "Tools", "AI enrichment"}

// signInSettings are settings of plugins that give a sign-in setting no group.
var signInSettings = []string{"user", "username", "email", "client_id", "authentication", "auth", "credentials", "credentials_file", "credentials_path"}

// readingSettings copies the settings of a config that say what a run reads, with their defaults. A new login is no wish to read less, but just when a right is lost, and a number, such as a page size or a timeout, is what somebody changes to get a run to work.
func readingSettings(config map[string]interface{}, configSpec []pluginsdk.ConfigField) (map[string]interface{}, error) {
	settings, err := connectionSettings(config, configSpec, extractSensitiveFieldsFromSpec(configSpec, ""), nil)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(settings, func(key string, value interface{}) bool {
		_, isNumber := value.(float64)
		return isNumber || key == SettingsFingerprint || slices.ContainsFunc(signInSettings, func(name string) bool { return SameSetting(key, name) }) ||
			slices.ContainsFunc(configSpec, func(f pluginsdk.ConfigField) bool {
				return SameSetting(key, f.Name) && slices.Contains(notAboutReading, f.Group)
			})
	})
	return settings, nil
}

// Fingerprint is a hash of the settings in a config that say what a run reads, secrets left out. It leaves out the defaults too, so that an update of the plugin with a new setting doesn't change it. It is "" for a config that can't be told apart from another.
func Fingerprint(config RawPluginConfig, configSpec []pluginsdk.ConfigField) string {
	settings, err := readingSettings(config, withoutDefaults(configSpec))
	if err != nil {
		return ""
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func withoutDefaults(fields []pluginsdk.ConfigField) []pluginsdk.ConfigField {
	out := slices.Clone(fields)
	for i := range out {
		out[i].Default, out[i].Fields = nil, withoutDefaults(out[i].Fields)
	}
	return out
}

// ReadsOtherwise reports whether somebody changed what a pipeline reads between two of its runs, given the configs the runs are stored with. The filter doesn't count, as what it leaves out is known by name. Where the server can't tell, nothing changed.
func ReadsOtherwise(pluginID string, before, now RawPluginConfig) bool {
	was, _ := before[SettingsFingerprint].(string)
	is, _ := now[SettingsFingerprint].(string)
	if was != "" && is != "" {
		return was != is
	}
	entry, err := GetRegistry().Get(pluginID)
	// A run from before the server loaded the plugin is stored with nothing but the settings every plugin shares.
	if err != nil || len(SharedConfigFields(before)) == len(before) || len(SharedConfigFields(now)) == len(now) {
		return false
	}
	a, errA := readingSettings(before, entry.Meta.ConfigSpec)
	b, errB := readingSettings(now, entry.Meta.ConfigSpec)
	return errA == nil && errB == nil && !reflect.DeepEqual(a, b)
}

// isGroup reports whether a setting is a group of settings with names of their own.
func isGroup(field pluginsdk.ConfigField) bool {
	return field.Type == pluginsdk.FieldTypeObject && !field.IsArray && len(field.Fields) > 0
}

func fillDefaults(settings map[string]interface{}, fields []pluginsdk.ConfigField) error {
	for _, field := range fields {
		value := settings[field.Name]
		if isGroup(field) {
			for _, key := range SettingKeys(settings, field.Name) {
				nested, ok := settings[key].(map[string]interface{})
				if !ok {
					continue
				}
				// A group with nothing in it, or only switches that are off, is left as it is, since plugins differ in what it means: Kafka reads such a tls as off, though without one TLS is on, and a stored password must not follow such a change
				var filled map[string]interface{}
				if err := jsonCopy(nested, &filled); err != nil {
					return err
				}
				if pruneEmpty(filled, nil); isAllZero(filled) {
					maps.DeleteFunc(nested, func(_ string, v interface{}) bool { return v == nil })
					continue
				}
				pruneEmpty(nested, field.Fields)
				if err := fillDefaults(nested, field.Fields); err != nil {
					return err
				}
			}
			continue
		}
		if list, ok := listDefault(field); ok {
			if items, isList := value.([]interface{}); value == nil || (isList && len(items) == 0) {
				settings[field.Name] = list
			}
			continue
		}
		// Null is not the default: a plugin reads it as false where the default is true
		if field.Default != nil && len(SettingKeys(settings, field.Name)) == 0 {
			var def interface{}
			if err := jsonCopy(field.Default, &def); err != nil {
				return err
			}
			settings[field.Name] = def
		}
	}
	return nil
}

// isAllZero reports whether a JSON value reads the same as one that was never given.
func isAllZero(value interface{}) bool {
	switch v := value.(type) {
	case map[string]interface{}:
		for _, nested := range v {
			if !isAllZero(nested) {
				return false
			}
		}
		return true
	case []interface{}:
		return len(v) == 0
	default:
		return value == nil || value == false || value == "" || value == float64(0)
	}
}

// hasSingleDefault reports whether a setting that is neither a group nor a list has a default.
func hasSingleDefault(field pluginsdk.ConfigField) bool {
	_, isList := listDefault(field)
	return field.Default != nil && !isList && !isGroup(field)
}

// listDefault is the default of a list setting as a JSON list, whether the spec holds it as a list or as the JSON string the SDK reads from a default tag
func listDefault(field pluginsdk.ConfigField) ([]interface{}, bool) {
	if field.Default == nil || (field.Type != pluginsdk.FieldTypeMultiselect && !field.IsArray) {
		return nil, false
	}
	data, isString := field.Default.(string)
	if !isString {
		raw, err := json.Marshal(field.Default)
		if err != nil {
			return nil, false
		}
		data = string(raw)
	}
	var list []interface{}
	if err := json.Unmarshal([]byte(data), &list); err != nil || list == nil {
		return nil, false
	}
	return list, true
}

// pruneEmpty removes nulls, empty strings, empty lists and maps left empty, which, once defaults are filled in, a plugin reads the same as a setting that is not there. A group in fields stays when it is left empty, since to a plugin that differs from no group, and so does a null where a single setting has a default
func pruneEmpty(m map[string]interface{}, fields []pluginsdk.ConfigField) {
	for key, value := range m {
		switch v := value.(type) {
		case nil:
			if !slices.ContainsFunc(fields, func(f pluginsdk.ConfigField) bool { return hasSingleDefault(f) && SameSetting(key, f.Name) }) {
				delete(m, key)
			}
		case string:
			if v == "" {
				delete(m, key)
			}
		case []interface{}:
			if len(v) == 0 {
				delete(m, key)
			}
		case map[string]interface{}:
			var group []pluginsdk.ConfigField
			if i := slices.IndexFunc(fields, func(f pluginsdk.ConfigField) bool { return isGroup(f) && SameSetting(key, f.Name) }); i >= 0 {
				group = fields[i].Fields
			}
			pruneEmpty(v, group)
			if len(v) == 0 && group == nil {
				delete(m, key)
			}
		}
	}
}

func jsonCopy(from, to interface{}) error {
	data, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, to)
}

// fieldLabel is the label of the setting at a dotted path, or its name when the plugin gives it no label
func fieldLabel(fields []pluginsdk.ConfigField, path string) string {
	label := path
	for _, part := range strings.Split(path, ".") {
		var found *pluginsdk.ConfigField
		for i := range fields {
			if fields[i].Name == part {
				found = &fields[i]
				break
			}
		}
		if found == nil {
			return label
		}
		label = found.Name
		if found.Label != "" {
			label = found.Label
		}
		fields = found.Fields
	}
	return label
}

// joinLabels lists labels as "A, B and C"
func joinLabels(labels []string) string {
	if len(labels) <= 1 {
		return strings.Join(labels, "")
	}
	return strings.Join(labels[:len(labels)-1], ", ") + " and " + labels[len(labels)-1]
}

func extractSensitiveFieldsFromSpec(fields []pluginsdk.ConfigField, prefix string) []string {
	var sensitive []string

	for _, field := range fields {
		fullPath := field.Name
		if prefix != "" {
			fullPath = prefix + field.Name
		}

		if field.Sensitive {
			sensitive = append(sensitive, fullPath)
		}

		// Recursively check nested fields
		if field.Type == pluginsdk.FieldTypeObject && len(field.Fields) > 0 {
			nestedFields := extractSensitiveFieldsFromSpec(field.Fields, fullPath+".")
			sensitive = append(sensitive, nestedFields...)
		}
	}

	return sensitive
}
