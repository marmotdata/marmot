package imageproc

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func createTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func createTestGIF(t *testing.T, w, h, frames int) []byte {
	t.Helper()
	g := &gif.GIF{}
	for range frames {
		palette := color.Palette{color.Black, color.White}
		img := image.NewPaletted(image.Rect(0, 0, w, h), palette)
		g.Image = append(g.Image, img)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buf, g))
	return buf.Bytes()
}

func TestSanitizeJPEG(t *testing.T) {
	data := createTestJPEG(t, 100, 80)
	result, err := SanitizeImage(data, "image/jpeg")
	require.NoError(t, err)
	assert.Equal(t, "image/jpeg", result.ContentType)
	assert.NotEmpty(t, result.Data)

	// Verify round-trip produces a valid JPEG
	img, err := jpeg.Decode(bytes.NewReader(result.Data))
	require.NoError(t, err)
	assert.Equal(t, 100, img.Bounds().Dx())
	assert.Equal(t, 80, img.Bounds().Dy())
}

func TestSanitizePNG(t *testing.T) {
	data := createTestPNG(t, 50, 60)
	result, err := SanitizeImage(data, "image/png")
	require.NoError(t, err)
	assert.Equal(t, "image/png", result.ContentType)

	img, err := png.Decode(bytes.NewReader(result.Data))
	require.NoError(t, err)
	assert.Equal(t, 50, img.Bounds().Dx())
	assert.Equal(t, 60, img.Bounds().Dy())
}

func TestSanitizeGIF(t *testing.T) {
	data := createTestGIF(t, 30, 30, 1)
	result, err := SanitizeImage(data, "image/gif")
	require.NoError(t, err)
	assert.Equal(t, "image/gif", result.ContentType)

	g, err := gif.DecodeAll(bytes.NewReader(result.Data))
	require.NoError(t, err)
	require.Len(t, g.Image, 1)
	assert.Equal(t, 30, g.Image[0].Bounds().Dx())
}

func TestSanitizeGIFAnimated(t *testing.T) {
	data := createTestGIF(t, 20, 20, 3)
	result, err := SanitizeImage(data, "image/gif")
	require.NoError(t, err)
	assert.Equal(t, "image/gif", result.ContentType)

	g, err := gif.DecodeAll(bytes.NewReader(result.Data))
	require.NoError(t, err)
	assert.Len(t, g.Image, 3)
}

func TestDimensionsTooLarge(t *testing.T) {
	// Create a PNG with dimensions exceeding the limit
	// We use a small buffer with a crafted PNG header to avoid allocating huge memory
	data := createTestPNG(t, 10001, 1)
	_, err := SanitizeImage(data, "image/png")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDimensionsTooLarge)
}

func TestDimensionsTooLargeHeight(t *testing.T) {
	data := createTestPNG(t, 1, 10001)
	_, err := SanitizeImage(data, "image/png")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDimensionsTooLarge)
}

func TestCorruptData(t *testing.T) {
	// Data that starts with JPEG magic bytes but is corrupt
	data := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0x4A, 0x46, 0x49, 0x46, 0x00, 0x01}
	_, err := SanitizeImage(data, "image/jpeg")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDecodeFailed)
}

func TestUnsupportedFormat(t *testing.T) {
	data := []byte("this is not an image at all")
	_, err := SanitizeImage(data, "image/png")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestPolyglotStripping(t *testing.T) {
	// Create a valid PNG and append a JavaScript payload
	data := createTestPNG(t, 10, 10)
	polyglot := make([]byte, len(data)+len("<script>alert('xss')</script>"))
	copy(polyglot, data)
	copy(polyglot[len(data):], "<script>alert('xss')</script>")

	result, err := SanitizeImage(polyglot, "image/png")
	require.NoError(t, err)
	assert.Equal(t, "image/png", result.ContentType)

	// Re-encoded output should not contain the injected payload
	assert.NotContains(t, string(result.Data), "script")
	assert.NotEqual(t, polyglot, result.Data)
}

// allocatedDuring reports how many bytes fn allocated on the heap.
func allocatedDuring(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// pngChunk frames one PNG chunk with its length and checksum.
func pngChunk(kind string, body []byte) []byte {
	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, uint32(len(body))) //nolint:gosec // G115: test chunks are far below 4 GiB
	out.WriteString(kind)
	out.Write(body)
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(kind), body...)))
	return out.Bytes()
}

// streamedBlankPNG builds a valid all-black greyscale PNG of any size one row at a time, so the test itself never holds the decoded image.
func streamedBlankPNG(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var idat bytes.Buffer
	zw := zlib.NewWriter(&idat)
	row := make([]byte, 1+w)
	for range h {
		_, err := zw.Write(row)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())

	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 0 // greyscale

	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	out.Write(pngChunk("IHDR", ihdr))
	out.Write(pngChunk("IDAT", idat.Bytes()))
	out.Write(pngChunk("IEND", nil))
	return out.Bytes()
}

// withJPEGSize rewrites the frame size in a small JPEG's SOF header so it claims w by h while carrying only the small image's data.
func withJPEGSize(t *testing.T, data []byte, w, h uint16) []byte {
	t.Helper()
	out := bytes.Clone(data)
	for i := 2; i+9 < len(out); i++ {
		if out[i] == 0xFF && (out[i+1] == 0xC0 || out[i+1] == 0xC2) {
			binary.BigEndian.PutUint16(out[i+5:], h)
			binary.BigEndian.PutUint16(out[i+7:], w)
			return out
		}
	}
	t.Fatal("no SOF marker in test JPEG")
	return nil
}

// withPNGSize rewrites a small PNG's IHDR so it claims w by h while carrying only the small image's data.
func withPNGSize(t *testing.T, data []byte, w, h uint32) []byte {
	t.Helper()
	out := bytes.Clone(data)
	require.Equal(t, "IHDR", string(out[12:16]))
	binary.BigEndian.PutUint32(out[16:], w)
	binary.BigEndian.PutUint32(out[20:], h)
	binary.BigEndian.PutUint32(out[29:], crc32.ChecksumIEEE(out[12:29]))
	return out
}

// withGIFSize rewrites a single-frame GIF's logical screen and frame descriptor so both claim w by h.
func withGIFSize(t *testing.T, data []byte, w, h uint16) []byte {
	t.Helper()
	out := bytes.Clone(data)
	binary.LittleEndian.PutUint16(out[6:], w)
	binary.LittleEndian.PutUint16(out[8:], h)
	i := bytes.IndexByte(out[13:], 0x2C)
	require.GreaterOrEqual(t, i, 0)
	i += 13
	binary.LittleEndian.PutUint16(out[i+5:], w)
	binary.LittleEndian.PutUint16(out[i+7:], h)
	return out
}

// webpVP8XHeader builds an extended WebP header that declares a w by h canvas followed by a lossless bitstream of the same size with no pixel data.
func webpVP8XHeader(w, h uint32) []byte {
	// Each canvas side is a 24-bit little-endian field, so the top byte of a 32-bit write is overwritten by the next field or left as padding.
	vp8x := make([]byte, 11)
	binary.LittleEndian.PutUint32(vp8x[4:], w-1)
	binary.LittleEndian.PutUint32(vp8x[7:], h-1)
	vp8x = vp8x[:10]

	vp8l := make([]byte, 5)
	vp8l[0] = 0x2f
	bits := (w - 1) | (h-1)<<14
	binary.LittleEndian.PutUint32(vp8l[1:], bits)

	var body bytes.Buffer
	body.WriteString("WEBP")
	body.WriteString("VP8X")
	_ = binary.Write(&body, binary.LittleEndian, uint32(10))
	body.Write(vp8x)
	body.WriteString("VP8L")
	_ = binary.Write(&body, binary.LittleEndian, uint32(5))
	body.Write(vp8l)
	body.WriteByte(0)

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len())) //nolint:gosec // G115: the test header is a few dozen bytes
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestOversizedImagesAreRefusedBeforeDecoding(t *testing.T) {
	const budget = 8 << 20

	tests := []struct {
		name string
		data func(t *testing.T) []byte
	}{
		{"jpeg", func(t *testing.T) []byte { return withJPEGSize(t, createTestJPEG(t, 16, 16), 10000, 10000) }},
		{"png", func(t *testing.T) []byte { return withPNGSize(t, createTestPNG(t, 16, 16), 20000, 20000) }},
		{"png within each side but too many pixels", func(t *testing.T) []byte { return streamedBlankPNG(t, 10000, 10000) }},
		{"gif", func(t *testing.T) []byte { return withGIFSize(t, createTestGIF(t, 16, 16, 1), 10000, 10000) }},
		{"webp", func(t *testing.T) []byte { return webpVP8XHeader(10000, 10000) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := tt.data(t)
			var err error
			allocated := allocatedDuring(func() { _, err = SanitizeImage(data, "") })
			require.ErrorIs(t, err, ErrDimensionsTooLarge)
			assert.Less(t, allocated, uint64(budget), "refusing an oversized image should not allocate its pixels")
		})
	}
}

// animatedGIF encodes frames copies of one blank side by side frame; extra, when set, is inserted straight after the global colour table.
func animatedGIF(t *testing.T, side, frames int, extra []byte) []byte {
	t.Helper()
	frame := image.NewPaletted(image.Rect(0, 0, side, side), color.Palette{color.Black, color.White})
	g := &gif.GIF{}
	for range frames {
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buf, g))
	data := buf.Bytes()
	if extra == nil {
		return data
	}
	at := 13
	if data[10]&0x80 != 0 {
		at += 3 << (data[10]&0x07 + 1)
	}
	return append(append(append([]byte{}, data[:at]...), extra...), data[at:]...)
}

// A plain text extension always starts with 13 bytes whatever its first length byte says, so these bytes look like a terminator and a trailer to a reader that treats it as ordinary sub-blocks.
var misleadingPlainText = append([]byte{0x21, 0x01, 0x00, 0x3B}, append(make([]byte, 11), 0x00)...)

func TestGIFWithTooManyFramePixelsIsRefusedBeforeDecoding(t *testing.T) {
	tests := []struct {
		name string
		data func(t *testing.T) []byte
	}{
		{"many frames", func(t *testing.T) []byte { return animatedGIF(t, 2000, 26, nil) }},
		{"frames after a plain text extension", func(t *testing.T) []byte { return animatedGIF(t, 5000, 12, misleadingPlainText) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := tt.data(t)
			var err error
			allocated := allocatedDuring(func() { _, err = SanitizeImage(data, "image/gif") })
			require.ErrorIs(t, err, ErrDimensionsTooLarge)
			assert.Less(t, allocated, uint64(8<<20), "refusing an oversized animation should not allocate its frames")
		})
	}
}

// FuzzGIFFramePixelsMatchesDecoder checks that whenever Go's decoder reads a GIF, the frame count taken before decoding saw exactly the frames it decoded.
func FuzzGIFFramePixelsMatchesDecoder(f *testing.F) {
	small := func(frames int, extra []byte) []byte {
		img := image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{color.Black, color.White})
		g := &gif.GIF{}
		for range frames {
			g.Image = append(g.Image, img)
			g.Delay = append(g.Delay, 1)
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, g); err != nil {
			f.Fatal(err)
		}
		data := buf.Bytes()
		if extra == nil {
			return data
		}
		at := 13
		if data[10]&0x80 != 0 {
			at += 3 << (data[10]&0x07 + 1)
		}
		return append(append(append([]byte{}, data[:at]...), extra...), data[at:]...)
	}
	f.Add(small(1, nil))
	f.Add(small(3, nil))
	f.Add(small(2, misleadingPlainText))
	f.Add(small(2, []byte{0x21, 0x01, 0x0C, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 2, 0xAA, 0xBB, 0x00}))
	f.Add(small(2, []byte{0x21, 0xFE, 0x03, 'a', 'b', 'c', 0x00}))
	f.Add(small(2, []byte{0x21, 0xFF, 0x0B, 'N', 'E', 'T', 'S', 'C', 'A', 'P', 'E', '2', '.', '0', 0x03, 0x01, 0x00, 0x00, 0x00}))
	f.Add(small(2, []byte{0x21, 0xF9, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}))

	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := gif.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width*cfg.Height > 1<<16 {
			return
		}
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return
		}
		var decoded int64
		for _, m := range g.Image {
			decoded += int64(m.Bounds().Dx() * m.Bounds().Dy())
		}
		counted, err := gifFramePixels(data)
		require.NoError(t, err)
		assert.Equal(t, decoded, counted)
	})
}

func TestLargestAllowedImageIsAccepted(t *testing.T) {
	data := streamedBlankPNG(t, 10000, 2500)
	result, err := SanitizeImage(data, "image/png")
	require.NoError(t, err)
	assert.Equal(t, "image/png", result.ContentType)

	cfg, err := png.DecodeConfig(bytes.NewReader(result.Data))
	require.NoError(t, err)
	assert.Equal(t, 10000, cfg.Width)
	assert.Equal(t, 2500, cfg.Height)
}

func TestAnimatedGIFWithinFrameBudgetIsAccepted(t *testing.T) {
	frame := image.NewPaletted(image.Rect(0, 0, 1000, 1000), color.Palette{color.Black, color.White})
	g := &gif.GIF{}
	for range 50 {
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buf, g))

	result, err := SanitizeImage(buf.Bytes(), "image/gif")
	require.NoError(t, err)
	assert.Equal(t, "image/gif", result.ContentType)
}

func TestDecodingWaitsForAFreeSlot(t *testing.T) {
	data := createTestPNG(t, 10, 10)
	for range cap(decodeSlots) {
		decodeSlots <- struct{}{}
	}
	done := make(chan error, 1)
	go func() {
		_, err := SanitizeImage(data, "image/png")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("an image was decoded while every decode slot was taken (err %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	for range cap(decodeSlots) {
		<-decodeSlots
	}
	require.NoError(t, <-done)
}
