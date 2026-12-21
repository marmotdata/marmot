package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/rocketchat/rocketchat"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   rocketchat.Meta(),
		Source: &rocketchat.Source{},
	})
}
