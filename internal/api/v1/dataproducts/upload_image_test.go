package dataproducts

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/marmotdata/marmot/internal/core/dataproduct"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pngClaiming returns a small valid PNG whose header claims w by h.
func pngClaiming(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8))))
	out := buf.Bytes()
	binary.BigEndian.PutUint32(out[16:], w)
	binary.BigEndian.PutUint32(out[20:], h)
	binary.BigEndian.PutUint32(out[29:], crc32.ChecksumIEEE(out[12:29]))
	return out
}

func uploadProductImage(t *testing.T, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	// The service is given no store because every case here is refused before the data product is looked up.
	h := &Handler{dataProductService: dataproduct.NewService(nil)}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="icon.png"`)
	header.Set("Content-Type", "image/png")
	part, err := mw.CreatePart(header)
	require.NoError(t, err)
	_, err = part.Write(data)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/products/images/p1/icon", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.uploadImage(rec, req)
	return rec
}

func TestUploadProductImageRefusesOversizedDimensionsAsBadRequest(t *testing.T) {
	rec := uploadProductImage(t, pngClaiming(t, 20000, 20000))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "dimensions")
}

func TestUploadProductImageRefusesUnreadableImageAsBadRequest(t *testing.T) {
	data := pngClaiming(t, 8, 8)
	rec := uploadProductImage(t, data[:len(data)-20])
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
