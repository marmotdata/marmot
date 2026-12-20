package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/azuredevops/azuredevops"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   azuredevops.Meta(),
		Source: &azuredevops.Source{},
	})
}
