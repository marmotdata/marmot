package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/gitlab/gitlab"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   gitlab.Meta(),
		Source: &gitlab.Source{},
	})
}
