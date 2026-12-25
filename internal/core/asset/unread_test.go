package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestASchemaThatIsNoneIsUnread(t *testing.T) {
	for raw, unread := range map[string]bool{
		`{"outcome":"positive","n":1}`:      true,
		`[{"outcome":"positive"}]`:          true,
		`["positive"]`:                      true,
		`[1, 2]`:                            true,
		`{"outcome":"posi`:                  true,
		`[]`:                                false,
		`{ }`:                               false,
		`text`:                              false,
		`[]string`:                          false,
		`integer[]`:                         false,
		`{"type":"object","properties":{}}`: false,
		`{"type":"object","properties":{"a":{"type":"string"}}}`:      false,
		`[{"name":"a","type":"{\"type\":\"struct\",\"fields\":[]}"}]`: false,
		`[{"column_name":"a","data_type":"text"}]`:                    false,
	} {
		assert.Equal(t, unread, Unread(map[string]string{"value": raw}, Columns(map[string]string{"value": raw})[0]), raw)
	}
}
