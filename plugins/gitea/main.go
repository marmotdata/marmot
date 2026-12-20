package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/gitea/gitea"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   gitea.Meta(),
		Source: &gitea.Source{},
	})
}
