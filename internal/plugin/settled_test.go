package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// misreadSettings are settings whose names a plugin would read differently, each holding inner somewhere.
func misreadSettings(inner map[string]any, state string) map[string]map[string]any {
	return map[string]map[string]any{
		"at the top":    {"<<": inner},
		"a list of it":  {"<<": []any{inner}},
		"nested":        {"name": "w", "state_file": state, "filter": map[string]any{"<<": inner}},
		"inside a list": {"name": "w", "state_file": state, "external_links": []any{map[string]any{"<<": inner}}},
		"with no value": {"name": "w", "state_file": state, "<<": nil},
		"empty":         {"name": "w", "state_file": state, "<<": map[string]any{}},
		"with text":     {"name": "w", "state_file": state, "<<": "x"},
	}
}

// No call reaches a plugin's process with settings it would read under other names, with a file guard or without one.
func TestEveryCallRefusesMisreadNames(t *testing.T) {
	registerFakeQuerier(t)
	registerFakeActor(t)
	SetFileGuard(nil)
	querier, err := registeredSource("fakequerier")
	require.NoError(t, err)
	manager := NewInstanceManager(time.Minute)
	t.Cleanup(manager.Stop)
	host := NewToolHost(manager)
	ctx := context.Background()
	state := filepath.Join(t.TempDir(), "count")
	allowTools := func([]pluginsdk.ToolSpec) error { return nil }
	allowTriggers := func([]pluginsdk.TriggerSpec) error { return nil }
	tool := pluginsdk.ToolRequest{Tool: "set_count", Params: map[string]any{"count": 4}, Identity: "user:alice", Origin: "task_run:1", Precondition: "v1"}

	for where, config := range misreadSettings(map[string]any{"name": "hidden-value", "state_file": state}, state) {
		calls := map[string]func() error{
			"validate": func() error { _, err := querier.Validate(config); return err },
			"discover": func() error { _, err := querier.Discover(ctx, config); return err },
			"plan a query": func() error {
				_, err := manager.PlanQuery(ctx, "fakequerier", config, pluginsdk.QueryRequest{Statement: "SELECT 1"})
				return err
			},
			"run a query": func() error {
				_, err := manager.ExecuteQuery(ctx, "fakequerier", config, pluginsdk.QueryRequest{Statement: "SELECT 1"})
				return err
			},
			"plan a tool": func() error { _, err := host.PlanTool(ctx, "faketools", config, tool, allowTools); return err },
			"run a tool":  func() error { _, err := host.ExecuteTool(ctx, "faketools", config, tool, allowTools); return err },
			"trigger": func() error {
				_, err := host.WatchTrigger(ctx, "faketools", config, "file_added", nil, allowTriggers)
				return err
			},
			"save": func() error { return CheckConfigFiles("fakequerier", config) },
		}
		for call, do := range calls {
			t.Run(where+"/"+call, func(t *testing.T) {
				err := do()
				require.Error(t, err)
				assert.Contains(t, err.Error(), `cannot be given a setting named "<<"`)
				assert.NotContains(t, err.Error(), "hidden-value")
			})
		}
	}
	assert.NoFileExists(t, state)
}

// What a guard checks is what the plugin then reads, so the process gets the very settings that were checked.
func TestThePluginReadsWhatWasChecked(t *testing.T) {
	registerFakeActor(t)
	var checked map[string]any
	SetFileGuard(func(_ pluginsdk.Meta, config map[string]any) error { checked = config; return nil })
	t.Cleanup(func() { SetFileGuard(nil) })
	source, err := registeredSource("faketools")
	require.NoError(t, err)

	text := "one\r\ntwo\rthree\u0085four\u2028five \n\n"
	config := RawPluginConfig{"state_file": text, "say": map[string]string{"plan": "a"}, "tags": []string{"b"}}
	validated, err := source.Validate(config)
	require.NoError(t, err)
	got, err := json.Marshal(validated)
	require.NoError(t, err)
	want, err := json.Marshal(checked)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
	read, err := pluginsdk.UnmarshalConfig[struct {
		StateFile string `json:"state_file"`
	}](pluginsdk.RawConfig(config))
	require.NoError(t, err)
	assert.Equal(t, read.StateFile, checked["state_file"])
}

// Settling changes no ordinary setting: every character, in a name and in a value, is either read as it is or settles on what the plugin makes of it.
func TestSettlingKeepsOrdinarySettings(t *testing.T) {
	for r := rune(1); r < 0x3000; r++ {
		name, value := "a"+string(r)+"b", string(r)+"text"+string(r)
		settled, err := settle(pluginsdk.Meta{}, map[string]any{name: value, "list": []any{map[string]any{name: value}}})
		if err != nil {
			// Only what the plugin itself could not read either.
			_, unread := pluginsdk.UnmarshalConfig[map[string]any](pluginsdk.RawConfig{name: value})
			require.Error(t, unread, "%U", r)
			continue
		}
		require.Contains(t, settled, name, "%U", r)
		again, err := asRead(settled)
		require.NoError(t, err)
		require.Equal(t, settled, again, "%U", r)
		if r >= ' ' && r != 0x7f && r != 0x85 && r != 0x2028 && r != 0x2029 {
			require.Equal(t, value, settled[name], "%U", r)
		}
	}
	for _, name := range []string{"", "true", "null", "~", "1", "1.5", "0x10", "1e3", "2026-12-03", "=", "*a", "&a", "!!str a", "? a", "- a", "#a", "a: b", "<", "<<<", " <<", "-", "---", "_", "y", "no", "NaN", "0o7", "key\nother"} {
		config := map[string]any{name: name, "n": map[string]any{name: 5432.0, "t": true, "f": 0.25, "big": 1e21}}
		settled, err := settle(pluginsdk.Meta{}, config)
		require.NoError(t, err, "%q", name)
		assert.Equal(t, config, settled, "%q", name)
	}
	settled, err := settle(pluginsdk.Meta{}, nil)
	require.NoError(t, err)
	assert.Nil(t, settled)
	for _, key := range []string{"-----BEGIN KEY-----\r\nabc\r\n-----END KEY-----\r\n", strings.Repeat("line of text ", 40) + "\n"} {
		_, err := settle(pluginsdk.Meta{}, map[string]any{"key": key})
		require.NoError(t, err)
	}
}

// Settings stored before such names were refused show nothing of what is inside, and what is shown can be saved.
func TestMisreadNamesAreNotShown(t *testing.T) {
	spec := []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}}
	for where, config := range misreadSettings(map[string]any{"password": "hunter2", "host": "db"}, "") {
		t.Run(where, func(t *testing.T) {
			config["tags"] = []any{"a"}
			masked := MaskSensitiveFieldsFromSpec(config, spec)
			shared := SharedConfigFields(config)
			tagged := RawPluginConfig(config).MaskSensitiveFields(struct{}{})
			for _, shown := range []RawPluginConfig{masked, shared, tagged} {
				assert.NotContains(t, fmt.Sprint(shown), "hunter2")
				assert.NoError(t, CheckSettingNames(shown))
			}
			assert.Equal(t, []any{"a"}, masked["tags"])
			assert.Equal(t, []any{"a"}, shared["tags"])
			if strings.Contains(fmt.Sprint(config), "hunter2") {
				assert.Contains(t, SecretValues(config, spec), "hunter2")
			}
		})
	}
}

func TestASecretWrittenAsANumberIsMasked(t *testing.T) {
	spec := []pluginsdk.ConfigField{{Name: "password", Sensitive: true}, {Name: "headers", Sensitive: true}, {Name: "port"}}
	config := map[string]any{"password": 12345.0, "headers": map[string]any{"a": true, "b": nil}, "port": 5432.0}
	masked := MaskSensitiveFieldsFromSpec(config, spec)
	assert.Equal(t, RawPluginConfig{"password": SensitiveMask, "headers": map[string]any{"a": SensitiveMask, "b": nil}, "port": 5432.0}, masked)

	incoming := map[string]any(masked)
	require.NoError(t, RestoreMaskedFieldsFromSpec(incoming, config, spec))
	assert.Equal(t, config, incoming)
}
