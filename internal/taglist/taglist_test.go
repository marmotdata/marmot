package taglist

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClean(t *testing.T) {
	assert.Equal(t, []string{"b", "a", " "}, Clean([]string{"b", "", "a", "b", " ", ""}))
	assert.Equal(t, []string{}, Clean([]string{""}), "a list of nothing but empty tags still says that there are none")
	assert.Nil(t, Clean(nil), "no list says nothing about the tags")
}
