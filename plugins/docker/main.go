package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/docker/docker"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   docker.Meta(),
		Source: &docker.Source{},
	})
}
