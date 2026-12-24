package imageproc

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// manyScans is a progressive JPEG of about size bytes in which every 16 bytes make the decoder go through the whole image once more.
func manyScans(w, h, size int) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8, 0xFF, 0xDB, 0, 67, 0})
	b.Write(bytes.Repeat([]byte{1}, 64))
	b.Write([]byte{0xFF, 0xC2, 0, 11, 8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), 1, 1, 0x11, 0}) //nolint:gosec // the bytes of a size
	// One code, which skips as many blocks as the 14 bits after it say
	b.Write([]byte{0xFF, 0xC4, 0, 20, 0x10, 1})
	b.Write(append(make([]byte, 15), 0xE0))
	bits := uint64(0)
	for range 3 {
		bits = bits<<15 | 0b11101000010010
	}
	bits = bits<<3 | 7
	scan := []byte{0xFF, 0xDA, 0, 8, 1, 1, 0, 1, 63, 0x10}
	for i := 5; i >= 0; i-- {
		scan = append(scan, byte(bits>>(8*i))) //nolint:gosec // one byte at a time
	}
	for b.Len() < size {
		b.Write(scan)
	}
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}

// A photo takes about ten scans. This file is a hundredth of what is read from a web page, and the time grows with its size.
func TestReviewAnImageOfManyScansTakesNoTime(t *testing.T) {
	file := manyScans(3000, 2000, 20<<10)
	for name, do := range map[string]func(){
		"a logo":              func() { _, _ = Logo(file) },
		"a picture in a page": func() { _, _ = SanitizeImage(file, "image/jpeg") },
	} {
		begun := time.Now()
		do()
		took := time.Since(begun)
		t.Log(name, took)
		assert.Less(t, took, 2*time.Second, name)
	}
}

func TestADecodingStopsWithItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var file bytes.Buffer
	require.NoError(t, png.Encode(&file, image.NewRGBA(image.Rect(0, 0, 2000, 2000))))
	started := reader{ctx, bytes.NewReader(file.Bytes())}
	_, err := started.Read(make([]byte, 10))
	require.NoError(t, err)
	cancel()
	_, err = png.Decode(started)
	require.ErrorIs(t, err, context.Canceled)
	_, err = LogoWithin(ctx, file.Bytes())
	require.ErrorIs(t, err, context.Canceled)
}

func TestAPhotosScansAreFine(t *testing.T) {
	scan := []byte{0xFF, 0xDA, 0, 8, 1}
	photo := append([]byte{0xFF, 0xD8}, bytes.Repeat(scan, maxScans)...)
	// Chance puts the marker in what follows a picture, such as the film of a moving photo, but not with a length that fits
	photo = append(photo, bytes.Repeat([]byte{0xFF, 0xDA, 7, 9, 0xFF, 0xDA, 0, 12, 1}, 100)...)
	require.NoError(t, checkScans(photo))
	require.ErrorIs(t, checkScans(append(photo, scan...)), ErrDecodeFailed)
}
