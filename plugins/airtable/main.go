package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/airtable/airtable"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   airtable.Meta(),
		Source: &airtable.Source{},
	})
}
