package glue

import "testing"

// TestFormatParametersIsStable checks the parameters string is the same on every call whatever order Go iterates the map in, so a rerun does not rewrite the metadata.
func TestFormatParametersIsStable(t *testing.T) {
	params := map[string]string{"classification": "parquet", "compressionType": "snappy", "typeOfData": "file", "owner": "data", "EXTERNAL": "TRUE", "skip.header": "1"}
	want := "EXTERNAL=TRUE, classification=parquet, compressionType=snappy, owner=data, skip.header=1, typeOfData=file"
	for i := 0; i < 50; i++ {
		if got := formatParameters(params); got != want {
			t.Fatalf("call %d: formatParameters = %q, want %q", i, got, want)
		}
	}
}
