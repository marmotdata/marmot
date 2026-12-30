// Command lingers is a plugin for the test that no plugin outlives Marmot. It writes its process id into a directory and then answers, waits until it is told to stop or never comes back, as its config says.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// older, set when the binary is built, makes it one from before plugins watched whether their host is still there.
var older string

type Config struct {
	Pids string `json:"pids"`
	Does string `json:"does"`
}

type Source struct{}

func note(raw pluginsdk.RawConfig, as string) (string, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return "", err
	}
	name := filepath.Join(config.Pids, fmt.Sprintf("%s-%s.%d", as, config.Does, os.Getpid()))
	return config.Does, os.WriteFile(name, []byte(strconv.Itoa(os.Getpid())), 0o600)
}

func (*Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	does, err := note(raw, "validate")
	if does == "never-validates" {
		select {}
	}
	return raw, err
}

func (*Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	does, err := note(raw, "discover")
	if err != nil {
		return nil, err
	}
	switch does {
	case "reads":
		<-ctx.Done()
		return nil, ctx.Err()
	case "hangs", "is-frozen":
		select {}
	}
	return &pluginsdk.DiscoveryResult{}, nil
}

func (*Source) PlanQuery(_ context.Context, raw pluginsdk.RawConfig, _ pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	_, err := note(raw, "query")
	return &pluginsdk.QueryPlan{}, err
}

func (*Source) ExecuteQuery(context.Context, pluginsdk.RawConfig, pluginsdk.QueryRequest, func(pluginsdk.QueryResultChunk) error) error {
	return nil
}

func main() {
	outliveParent()
	// A test run that is itself killed cleans nothing up. It is longer than any test waits, so that no test takes this for Marmot's doing.
	time.AfterFunc(2*time.Minute, func() { os.Exit(3) })
	if older != "" {
		// The SDK only watches a host that names the versions it speaks.
		_ = os.Unsetenv("PLUGIN_PROTOCOL_VERSIONS")
	}
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   pluginsdk.Meta{ID: "lingers", Name: "Lingers", Description: "Test plugin that may outlive its host", Icon: "lingers", Category: "test", ConfigSpec: pluginsdk.GenerateConfigSpec(Config{})},
		Source: &Source{},
	})
}
