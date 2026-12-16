package plugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/crypto"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// EncryptConfig encrypts sensitive fields in a plugin config using the ConfigSpec, including fields nested inside object fields
func EncryptConfig(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor) error {
	return transformSensitiveFields(config, configSpec, func(path, value string) (string, error) {
		encrypted, err := encryptor.EncryptString(value)
		if err != nil {
			return "", fmt.Errorf("encrypting field %s: %w", path, err)
		}
		return encrypted, nil
	})
}

// DecryptConfig decrypts sensitive fields in a plugin config using the ConfigSpec, including fields nested inside object fields
func DecryptConfig(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor) error {
	return decryptConfig(config, configSpec, encryptor, nil)
}

// decryptConfig is DecryptConfig that passes through a value at one of the unsettled paths that is not ciphertext, since a field that has just become sensitive may still be stored in plaintext
func decryptConfig(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor, unsettled []string) error {
	return transformSensitiveFields(config, configSpec, func(path, value string) (string, error) {
		if slices.Contains(unsettled, path) && !crypto.LooksEncrypted(value) {
			return value, nil
		}
		decrypted, err := encryptor.DecryptString(value)
		if err != nil {
			return "", fmt.Errorf("decrypting field %s: %w", path, err)
		}
		return decrypted, nil
	})
}

// EncryptPlaintextFields encrypts sensitive fields that are not already ciphertext and reports whether any changed, healing configs stored before nested fields were encrypted or while encryption was off
func EncryptPlaintextFields(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor) (bool, error) {
	changed := false
	err := transformSensitiveFields(config, configSpec, func(path, value string) (string, error) {
		// Values shaped like ciphertext are left alone even if they do not decrypt, so a wrong key can never wrap real ciphertext a second time.
		if value == SensitiveMask || crypto.LooksEncrypted(value) {
			return value, nil
		}
		encrypted, err := encryptor.EncryptString(value)
		if err != nil {
			return "", fmt.Errorf("encrypting field %s: %w", path, err)
		}
		changed = true
		return encrypted, nil
	})
	return changed, err
}

// transformSensitiveFields replaces every non-empty string at a sensitive path in config with the result of transform, including each object of a list along the path and each string a sensitive map or list holds, copying nested maps and lists on the way down so a shallow copy of config never changes its source
func transformSensitiveFields(config map[string]interface{}, configSpec []pluginsdk.ConfigField, transform func(path, value string) (string, error)) error {
	var err error
	for _, path := range extractSensitiveFieldsFromSpec(configSpec, "") {
		visitPath(config, path, true, func(parent map[string]interface{}, key string) {
			value, ok := parent[key]
			if !ok || err != nil {
				return
			}
			var transformed interface{}
			transformed, err = transformSecret(value, func(s string) (string, error) { return transform(path, s) })
			if err == nil {
				parent[key] = transformed
			}
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// transformSecret applies transform to a sensitive value: to the value itself when it is a string, or to each string it holds when it is a map or list of free settings, such as client properties that may carry a credential, returning copies so the source is left alone
func transformSecret(value interface{}, transform func(string) (string, error)) (interface{}, error) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return v, nil
		}
		return transform(v)
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, nested := range v {
			transformed, err := transformSecret(nested, transform)
			if err != nil {
				return nil, err
			}
			out[key] = transformed
		}
		return out, nil
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, nested := range v {
			transformed, err := transformSecret(nested, transform)
			if err != nil {
				return nil, err
			}
			out[i] = transformed
		}
		return out, nil
	}
	return value, nil
}

// visitPath walks a dotted path through config and calls visit with each map that holds its final key, descending into every object of a list met along the way; when writable is set it replaces each map and list along the path with a copy before descending, so changes made through visit never reach a map or list the caller shares
func visitPath(m map[string]interface{}, path string, writable bool, visit func(parent map[string]interface{}, key string)) {
	visitParts(m, strings.Split(path, "."), writable, visit)
}

func visitParts(m map[string]interface{}, parts []string, writable bool, visit func(parent map[string]interface{}, key string)) {
	if m == nil {
		return
	}
	if len(parts) == 1 {
		visit(m, parts[0])
		return
	}
	switch next := m[parts[0]].(type) {
	case map[string]interface{}:
		if writable {
			next = maps.Clone(next)
			m[parts[0]] = next
		}
		visitParts(next, parts[1:], writable, visit)
	case []interface{}:
		if writable {
			next = slices.Clone(next)
			m[parts[0]] = next
		}
		for i, item := range next {
			obj, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			if writable {
				obj = maps.Clone(obj)
				next[i] = obj
			}
			visitParts(obj, parts[1:], writable, visit)
		}
	}
}

// visitPathPair walks a dotted path through config and previous together as visitPath does without copying, pairing the objects of a list by position, and calls visit with the map holding the final key in config and the matching map in previous, which is nil where previous has no such place
func visitPathPair(m, previous map[string]interface{}, path string, visit func(parent, prevParent map[string]interface{}, key string)) {
	visitPartsPair(m, previous, strings.Split(path, "."), visit)
}

func visitPartsPair(m, previous map[string]interface{}, parts []string, visit func(parent, prevParent map[string]interface{}, key string)) {
	if m == nil {
		return
	}
	if len(parts) == 1 {
		visit(m, previous, parts[0])
		return
	}
	switch next := m[parts[0]].(type) {
	case map[string]interface{}:
		prevNext, _ := previous[parts[0]].(map[string]interface{})
		visitPartsPair(next, prevNext, parts[1:], visit)
	case []interface{}:
		prevList, _ := previous[parts[0]].([]interface{})
		for i, item := range next {
			obj, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			var prevObj map[string]interface{}
			if i < len(prevList) {
				prevObj, _ = prevList[i].(map[string]interface{})
			}
			visitPartsPair(obj, prevObj, parts[1:], visit)
		}
	}
}

// EncryptConfigForPlugin encrypts sensitive fields for a specific plugin by ID
func EncryptConfigForPlugin(pluginID string, config map[string]interface{}, encryptor *crypto.Encryptor) error {
	entry, err := GetRegistry().Get(pluginID)
	if err != nil {
		return fmt.Errorf("getting plugin: %w", err)
	}

	return EncryptConfig(config, entry.Meta.ConfigSpec, encryptor)
}

// DecryptConfigForPlugin decrypts sensitive fields for a specific plugin by ID
func DecryptConfigForPlugin(pluginID string, config map[string]interface{}, encryptor *crypto.Encryptor) error {
	return GetRegistry().DecryptConfig(pluginID, config, encryptor)
}
