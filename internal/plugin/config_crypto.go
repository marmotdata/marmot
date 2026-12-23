package plugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/crypto"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// EncryptConfig encrypts sensitive fields in a plugin config using the ConfigSpec, including fields nested inside object fields
func EncryptConfig(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor) error {
	return transformSensitiveFields(config, configSpec, func(path, value string, _ bool) (string, error) {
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

// decryptConfig is DecryptConfig that passes through a value at one of the unsettled paths that is not ciphertext, since a field that has just become sensitive may still be stored in plaintext. So may one written in another letter case than the spec, which releases up to 0.16 did not encrypt, so there whatever does not decrypt is passed through
func decryptConfig(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor, unsettled []string) error {
	return transformSensitiveFields(config, configSpec, func(path, value string, asSpelled bool) (string, error) {
		if slices.Contains(unsettled, path) && !crypto.LooksEncrypted(value) {
			return value, nil
		}
		decrypted, err := encryptor.DecryptString(value)
		if err != nil && !asSpelled {
			if crypto.LooksEncrypted(value) {
				log.Warn().Str("setting", path).Msg("A stored secret cannot be decrypted and is used as it is. If the source refuses it, enter it again in the pipeline")
			}
			return value, nil
		}
		if err != nil {
			return "", fmt.Errorf("decrypting field %s: %w", path, err)
		}
		return decrypted, nil
	})
}

// EncryptPlaintextFields encrypts sensitive fields that are not already ciphertext and reports whether any changed, healing configs stored before nested fields were encrypted or while encryption was off
func EncryptPlaintextFields(config map[string]interface{}, configSpec []pluginsdk.ConfigField, encryptor *crypto.Encryptor) (bool, error) {
	changed := false
	err := transformSensitiveFields(config, configSpec, func(path, value string, asSpelled bool) (string, error) {
		// A name in another letter case is encrypted when the pipeline is next saved, because the release before could not read it if a start had encrypted it.
		if !asSpelled {
			return value, nil
		}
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
func transformSensitiveFields(config map[string]interface{}, configSpec []pluginsdk.ConfigField, transform func(path, value string, asSpelled bool) (string, error)) error {
	var err error
	for _, path := range extractSensitiveFieldsFromSpec(configSpec, "") {
		visitPath(config, path, true, func(parent map[string]interface{}, key string, asSpelled bool) {
			value, ok := parent[key]
			if !ok || err != nil {
				return
			}
			var transformed interface{}
			transformed, err = transformSecret(value, func(s string) (string, error) { return transform(path, s, asSpelled) })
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

// visitPath walks a dotted path through config and calls visit with each map that holds its final key and that key as the map spells it, saying whether the whole path is spelled as given, descending into every object of a list met along the way; when writable is set it replaces each map and list along the path with a copy before descending, so changes made through visit never reach a map or list the caller shares
func visitPath(m map[string]interface{}, path string, writable bool, visit func(parent map[string]interface{}, key string, asSpelled bool)) {
	visitParts(m, strings.Split(path, "."), true, writable, visit)
}

func visitParts(m map[string]interface{}, parts []string, asSpelled, writable bool, visit func(parent map[string]interface{}, key string, asSpelled bool)) {
	for _, key := range SettingKeys(m, parts[0]) {
		if len(parts) == 1 {
			visit(m, key, asSpelled && key == parts[0])
			continue
		}
		visitWithin(m, key, parts[1:], asSpelled && key == parts[0], writable, visit)
	}
}

// visitWithin goes on to the rest of a path in what m holds under key.
func visitWithin(m map[string]interface{}, key string, rest []string, asSpelled, writable bool, visit func(parent map[string]interface{}, key string, asSpelled bool)) {
	switch next := m[key].(type) {
	case map[string]interface{}:
		if writable {
			next = maps.Clone(next)
			m[key] = next
		}
		visitParts(next, rest, asSpelled, writable, visit)
	case []interface{}:
		if writable {
			next = slices.Clone(next)
			m[key] = next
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
			visitParts(obj, rest, asSpelled, writable, visit)
		}
	}
}

// visitPathPair walks a dotted path through config and previous together as visitPath does without copying, pairing the objects of a list by position, and calls visit with the map holding the final key in config, that key as the map spells it and what previous holds in the same place under any spelling
func visitPathPair(m, previous map[string]interface{}, path string, visit func(parent map[string]interface{}, key string, prevValue interface{}, hasPrev bool)) {
	visitPartsPair(m, previous, strings.Split(path, "."), visit)
}

func visitPartsPair(m, previous map[string]interface{}, parts []string, visit func(parent map[string]interface{}, key string, prevValue interface{}, hasPrev bool)) {
	for _, key := range SettingKeys(m, parts[0]) {
		prevValue, hasPrev := settingValue(previous, key)
		if len(parts) == 1 {
			visit(m, key, prevValue, hasPrev)
			continue
		}
		switch next := m[key].(type) {
		case map[string]interface{}:
			prevNext, _ := prevValue.(map[string]interface{})
			visitPartsPair(next, prevNext, parts[1:], visit)
		case []interface{}:
			prevList, _ := prevValue.([]interface{})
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
