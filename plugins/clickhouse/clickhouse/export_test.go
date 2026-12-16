package clickhouse

// TestPKI and NewTestPKI let the end-to-end tests in package clickhouse_test generate throwaway certificates.
type TestPKI = testPKI

var NewTestPKI = newTestPKI
