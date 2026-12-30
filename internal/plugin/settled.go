package plugin

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"

	"github.com/marmotdata/marmot/internal/safetext"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"sigs.k8s.io/yaml"
)

// maxShownSettingName bounds a setting's name in a message.
const maxShownSettingName = 60

// errSettingsUnreadable is for settings a plugin could not read at all. It says nothing of what they hold.
var errSettingsUnreadable = errors.New("the settings cannot be written out for the plugin. Look for an unusual character in them and remove it")

// asRead is config the way a plugin reads it: the SDK writes settings out as YAML and reads them back, which is not the same for every name and text.
func asRead(config map[string]any) (map[string]any, error) {
	if config == nil {
		return nil, nil
	}
	data, err := yaml.Marshal(config)
	if err != nil {
		return nil, errSettingsUnreadable
	}
	read := map[string]any{}
	if err := yaml.Unmarshal(data, &read); err != nil {
		return nil, errSettingsUnreadable
	}
	return read, nil
}

// everydayName matches the names nearly every setting has, which are read as they are.
var everydayName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// readAsIs reports whether a plugin reads a setting's name as Marmot does.
func readAsIs(name string) bool {
	if everydayName.MatchString(name) {
		return true
	}
	read, err := asRead(map[string]any{name: ""})
	_, ok := read[name]
	return err == nil && ok
}

// CheckSettingNames refuses settings with a name, at any depth, that a plugin reads differently than Marmot does, so that both mean the same setting by it. It names that setting and nothing under it.
func CheckSettingNames(config map[string]any) error {
	if name, found := misreadName(config); found {
		return fmt.Errorf("plugins cannot be given a setting named %q. Remove it from the settings. Saving the pipeline's form in Marmot does so", safetext.Truncate(safetext.Line(name), maxShownSettingName))
	}
	return nil
}

func misreadName(value any) (string, bool) {
	switch v := value.(type) {
	case map[string]any:
		for name, nested := range v {
			if !readAsIs(name) {
				return name, true
			}
			if found, ok := misreadName(nested); ok {
				return found, true
			}
		}
	case []any:
		for _, nested := range v {
			if found, ok := misreadName(nested); ok {
				return found, true
			}
		}
	}
	return "", false
}

// settle is what every call to a plugin passes its settings through: it returns them as the plugin will read them, having checked that very form, so what was checked and what is read cannot differ.
func settle(meta pluginsdk.Meta, config map[string]any) (map[string]any, error) {
	if err := CheckSettingNames(config); err != nil {
		return nil, err
	}
	settled, err := asRead(config)
	if err != nil {
		return nil, err
	}
	// Reading them once more must change nothing, because the plugin does so.
	again, err := asRead(settled)
	if err != nil || !reflect.DeepEqual(again, settled) {
		return nil, errSettingsUnreadable
	}
	if err := checkFiles(meta, settled); err != nil {
		return nil, err
	}
	return settled, nil
}

// settleFor is settle for a registered plugin, before a call on one of its processes.
func settleFor(pluginID string, config map[string]any) (map[string]any, error) {
	source, err := registeredSource(pluginID)
	if err != nil {
		return nil, err
	}
	return settle(sourceMeta(source), config)
}

// withoutMisread returns a copy of config to show, without what is under a name a plugin reads differently. Settings stored before such names were refused may have one, and saving what is shown leaves it out.
func withoutMisread(config map[string]any) map[string]any {
	shown, _ := readableNames(config).(map[string]any)
	return shown
}

func readableNames(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, nested := range v {
			if readAsIs(name) {
				out[name] = readableNames(nested)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, nested := range v {
			out[i] = readableNames(nested)
		}
		return out
	}
	return value
}
