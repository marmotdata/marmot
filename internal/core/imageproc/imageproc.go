package imageproc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"

	"golang.org/x/image/webp"
)

const (
	maxDimension = 10000
	// maxPixels caps width times height while still taking a 24 megapixel photo or a 6K screenshot; at the cap one decode needs about 100 MiB for an RGBA PNG and up to about 360 MiB for a progressive JPEG without chroma subsampling, whose coefficients take four bytes a pixel for each colour component on top of the image.
	maxPixels = 25_000_000
	// maxGIFPixels caps the area of every GIF frame added together; frames decode to one byte a pixel, so this is about the decoded size of maxPixels at four bytes a pixel.
	maxGIFPixels = 4 * maxPixels
	jpegQuality  = 90
)

// decodeSlots bounds how many images are decoded and re-encoded at once, so concurrent uploads near the cap cannot add up to more memory than a small server has.
var decodeSlots = make(chan struct{}, 2)

var (
	ErrDimensionsTooLarge = errors.New("image dimensions exceed the maximum allowed")
	ErrUnsupportedFormat  = errors.New("unsupported image format")
	ErrDecodeFailed       = errors.New("failed to decode image")
	ErrEncodeFailed       = errors.New("failed to encode image")
)

type SanitizeResult struct {
	Data        []byte
	ContentType string
}

// SanitizeImage re-encodes an image to strip any non-image payloads, refusing it from its header alone when its dimensions are over the limits so an oversized image is never decoded.
func SanitizeImage(data []byte, declaredContentType string) (*SanitizeResult, error) {
	decodeSlots <- struct{}{}
	defer func() { <-decodeSlots }()

	detected := http.DetectContentType(data)

	switch detected {
	case "image/jpeg":
		return sanitizeJPEG(data)
	case "image/png":
		return sanitizePNG(data)
	case "image/gif":
		return sanitizeGIF(data)
	case "image/webp":
		return sanitizeWebP(data)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, detected)
	}
}

func checkDimensions(w, h int) error {
	if w > maxDimension || h > maxDimension {
		return fmt.Errorf("%w: %dx%d is over %dpx on a side", ErrDimensionsTooLarge, w, h, maxDimension)
	}
	if int64(w)*int64(h) > maxPixels {
		return fmt.Errorf("%w: %dx%d is over %d pixels", ErrDimensionsTooLarge, w, h, maxPixels)
	}
	return nil
}

// decodeWithinLimits reads the image's size from its header and decodes it only when that size is within the limits.
func decodeWithinLimits(data []byte, decodeConfig func(io.Reader) (image.Config, error), decode func(io.Reader) (image.Image, error)) (image.Image, error) {
	cfg, err := decodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	if err := checkScans(data); err != nil {
		return nil, err
	}
	img, err := decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}
	return img, nil
}

// maxScans is how many times a JPEG may go through the whole picture. A progressive photo does so about ten times, and a file of a few hundred KB can ask for thousands.
const maxScans = 64

// checkScans refuses a JPEG of too many scans. It counts whatever a decoder could take for the start of one, wherever it stands, so it can only count too many: the marker, the length and the number of components that length is for.
func checkScans(data []byte) error {
	if !bytes.HasPrefix(data, []byte{0xFF, 0xD8}) {
		return nil
	}
	scans := 0
	for marker := []byte{0xFF, 0xDA, 0}; ; {
		at := bytes.Index(data, marker)
		if at < 0 || at+5 > len(data) {
			return nil
		}
		if n := data[at+4]; n >= 1 && n <= 4 && data[at+3] == 6+2*n {
			if scans++; scans > maxScans {
				return fmt.Errorf("%w: it has more than %d scans", ErrDecodeFailed, maxScans)
			}
		}
		data = data[at+2:]
	}
}

func sanitizeJPEG(data []byte) (*SanitizeResult, error) {
	img, err := decodeWithinLimits(data, jpeg.DecodeConfig, jpeg.Decode)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncodeFailed, err)
	}

	return &SanitizeResult{Data: buf.Bytes(), ContentType: "image/jpeg"}, nil
}

func sanitizePNG(data []byte) (*SanitizeResult, error) {
	img, err := decodeWithinLimits(data, png.DecodeConfig, png.Decode)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncodeFailed, err)
	}

	return &SanitizeResult{Data: buf.Bytes(), ContentType: "image/png"}, nil
}

func sanitizeGIF(data []byte) (*SanitizeResult, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	framePixels, err := gifFramePixels(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}
	if framePixels > maxGIFPixels {
		return nil, fmt.Errorf("%w: frames add up to %d pixels, over %d", ErrDimensionsTooLarge, framePixels, maxGIFPixels)
	}

	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncodeFailed, err)
	}

	return &SanitizeResult{Data: buf.Bytes(), ContentType: "image/gif"}, nil
}

var errGIFTruncated = errors.New("gif: truncated block")

// gifFramePixels walks a GIF's blocks without decompressing any of them and adds up the area of every frame, which is what decoding all its frames will allocate. It reads each block exactly as image/gif does, so the two cannot disagree on where a frame starts.
func gifFramePixels(data []byte) (int64, error) {
	const headerLen = 13
	if len(data) < headerLen {
		return 0, errGIFTruncated
	}
	pos := headerLen
	if data[10]&0x80 != 0 {
		pos += 3 << (data[10]&0x07 + 1)
	}

	skip := func(n int) error {
		if pos+n > len(data) {
			return errGIFTruncated
		}
		pos += n
		return nil
	}
	skipSubBlocks := func() error {
		for {
			if pos >= len(data) {
				return errGIFTruncated
			}
			n := int(data[pos])
			pos++
			if n == 0 {
				return nil
			}
			if err := skip(n); err != nil {
				return err
			}
		}
	}

	var total int64
	for {
		if pos >= len(data) {
			return 0, errGIFTruncated
		}
		block := data[pos]
		pos++
		switch block {
		case 0x21:
			if pos >= len(data) {
				return 0, errGIFTruncated
			}
			label := data[pos]
			pos++
			switch label {
			case 0x01: // plain text: 13 fixed bytes whatever the first says, then sub-blocks
				if err := skip(13); err != nil {
					return 0, err
				}
			case 0xF9: // graphic control: 6 fixed bytes and no sub-blocks
				if err := skip(6); err != nil {
					return 0, err
				}
				if data[pos-6] != 4 || data[pos-1] != 0 {
					return 0, errors.New("gif: invalid graphic control extension")
				}
				continue
			case 0xFE: // comment: sub-blocks only
			case 0xFF: // application: a length byte and that many bytes, then sub-blocks
				if pos >= len(data) {
					return 0, errGIFTruncated
				}
				n := int(data[pos])
				pos++
				if err := skip(n); err != nil {
					return 0, err
				}
			default:
				return 0, fmt.Errorf("gif: unknown extension 0x%02x", label)
			}
			if err := skipSubBlocks(); err != nil {
				return 0, err
			}
		case 0x2C: // image descriptor, optional local colour table, LZW code size, then sub-blocks
			if err := skip(9); err != nil {
				return 0, err
			}
			w := int64(binary.LittleEndian.Uint16(data[pos-5:]))
			h := int64(binary.LittleEndian.Uint16(data[pos-3:]))
			fields := data[pos-1]
			if fields&0x80 != 0 {
				if err := skip(3 << (fields&0x07 + 1)); err != nil {
					return 0, err
				}
			}
			if err := skip(1); err != nil {
				return 0, err
			}
			if err := skipSubBlocks(); err != nil {
				return 0, err
			}
			total += w * h
			if total > maxGIFPixels {
				return total, nil
			}
		case 0x3B: // trailer
			return total, nil
		default:
			return 0, fmt.Errorf("gif: unknown block type 0x%02x", block)
		}
	}
}

func sanitizeWebP(data []byte) (*SanitizeResult, error) {
	img, err := decodeWithinLimits(data, webp.DecodeConfig, webp.Decode)
	if err != nil {
		return nil, err
	}

	// No Go WebP encoder exists; re-encode as PNG (lossless for pixel data)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncodeFailed, err)
	}

	return &SanitizeResult{Data: buf.Bytes(), ContentType: "image/png"}, nil
}
