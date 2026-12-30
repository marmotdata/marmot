package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheCardNamesThePersonalColumns(t *testing.T) {
	cols := []catalogColumn{{name: "id"}, {name: "n.theme"}}
	_, personal := columnFacts(cols, []string{"n.theme"}, []QueryColumn{{Name: "n.theme"}})
	assert.Equal(t, []PersonalDataColumn{{Name: "n.theme", Read: true}}, personal, "a ClickHouse Nested column")
	_, personal = columnFacts(cols, []string{"$"}, []QueryColumn{{Name: "id"}})
	assert.Equal(t, []PersonalDataColumn{{Name: "id", Read: true}, {Name: "n.theme"}}, personal, "a mark on the whole schema")
}
