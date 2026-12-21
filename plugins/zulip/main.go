package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/zulip/zulip"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   zulip.Meta(),
		Source: &zulip.Source{},
	})
}
