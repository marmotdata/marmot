package docpages

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/docs"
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

func uploadPageImage(t *testing.T, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	// The service is given no store because every case here is refused before the page is looked up.
	h := &Handler{docsService: docs.NewService(nil)}
	body, err := json.Marshal(UploadImageRequest{Filename: "a.png", ContentType: "image/png", Data: base64.StdEncoding.EncodeToString(data)})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/docs/pages/p1/images", bytes.NewReader(body))
	req.SetPathValue("pageId", "p1")
	rec := httptest.NewRecorder()
	h.uploadImage(rec, req)
	return rec
}

func TestUploadImageRefusesOversizedDimensionsAsBadRequest(t *testing.T) {
	rec := uploadPageImage(t, pngClaiming(t, 20000, 20000))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "dimensions")
}

func TestUploadImageRefusesUnreadableImageAsBadRequest(t *testing.T) {
	data := pngClaiming(t, 8, 8)
	rec := uploadPageImage(t, data[:len(data)-20])
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
