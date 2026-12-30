package mlflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestURIsKeepTheirBucket(t *testing.T) {
	for in, want := range map[string]string{
		`s3://b/x@v1`:       `mrn://asset/bucket/s3/b`,
		`s3://b/ana@home/x`: `mrn://asset/bucket/s3/b`,
		`gs://b/x?a=1#y`:    `mrn://asset/bucket/gcs/b`,
		`/srv/x`:            ``,
	} {
		assert.Equal(t, want, bucketMRN(datasetURI(in)), "%q", in)
	}
}
