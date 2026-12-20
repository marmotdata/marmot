package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/salesforce/salesforce"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   salesforce.Meta(),
		Source: &salesforce.Source{},
	})
}
