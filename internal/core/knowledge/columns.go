package knowledge

import (
	"strings"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// ColumnNamed finds a column of an asset by the name someone gave it, whatever its case, and returns it as the schema writes it. A path into a column keeps what follows the column.
func ColumnNamed(schema map[string]string, name string) (string, bool) {
	columns, _ := assetdetail.Columns(schema)
	c, ok := columnAt(columns, name)
	if !ok {
		return "", false
	}
	if last := c.Name[strings.LastIndex(c.Name, ".")+1:]; strings.EqualFold(name, last) {
		return c.Name, true
	}
	return c.Name + name[min(len(c.Name), len(name)):], true
}

func columnAt(columns []assetdetail.Column, path string) (assetdetail.Column, bool) {
	for _, same := range []func(name string) bool{
		func(name string) bool { return path == name },
		func(name string) bool { return assetdetail.IsAt(strings.ToLower(path), strings.ToLower(name)) },
	} {
		for _, c := range columns {
			if same(c.Name) {
				return c, true
			}
		}
	}
	return assetdetail.Column{}, false
}

// columnNamed is ColumnNamed for a link someone saves, where a schema that cannot be read into columns leaves every name possible.
func columnNamed(schema map[string]string, name string) (string, bool) {
	if found, ok := ColumnNamed(schema, name); ok {
		return found, true
	}
	_, whole := assetdetail.Columns(schema)
	return name, !whole
}
