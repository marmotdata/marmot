package glue

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestLocationsKeepTheirBucket(t *testing.T) {
	for in, want := range map[string]string{
		`s3://b/x@v1`:           `b`,
		`s3a://b/ana@home/a b/`: `b`,
		`hdfs://nn/x`:           ``,
	} {
		assert.Equal(t, want, s3Bucket(in), "%q", in)
	}
}
