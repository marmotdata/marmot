package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/jenkins/jenkins"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   jenkins.Meta(),
		Source: &jenkins.Source{},
	})
}
