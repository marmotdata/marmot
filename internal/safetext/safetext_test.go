package safetext

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCleanDropsWhatAReaderCannotSee(t *testing.T) {
	assert.Equal(t, "abc", Clean("a\u202Eb\u200Bc"))
	assert.Equal(t, "hi", Clean("hi\U000E0049\U000E0067"))
	assert.Equal(t, "a\nb", Clean("a\u2028b"))
	assert.Equal(t, "a\nb", Clean("a\r\nb"))
	assert.Equal(t, "ok�", Clean("ok\xff"))
	// Joiners that spell a word or an emoji stay.
	assert.Equal(t, "👩\u200D💻", Clean("👩\u200D💻"))
	assert.Equal(t, "plain text", Clean("plain text"))
}

func TestLineKeepsAValueOnOneLine(t *testing.T) {
	assert.Equal(t, "a b c", Line(" a\nb\t c "))
	assert.Equal(t, "ab", Line("a\u2066b"))
}

func TestTruncateCutsOnARuneBoundary(t *testing.T) {
	assert.Equal(t, "é", Truncate("éé", 3))
	assert.Equal(t, "ab", Truncate("ab", 5))
}
