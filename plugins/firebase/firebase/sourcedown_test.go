package firebase

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A database whose collections cannot be listed must fail the run: succeeding with the database alone would tell Marmot that every collection under it is gone, and Marmot would withdraw them all.
func TestDiscover_CollectionListingFailureFailsTheRun(t *testing.T) {
	fake := &fakeAdmin{databases: fakeDatabases(), instances: fakeInstances(), project: fakeProject()}
	fake.collections = errCollections

	source := &Source{timeout: 500 * time.Millisecond}
	result, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id":                "marmot-demo",
		"endpoint":                  fake.start(t),
		"disable_auth":              true,
		"databases":                 []any{"(default)"},
		"include_realtime_database": false,
	})

	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "listing root collections")
}

// A Firestore failure must fail the run even when Realtime Database answered, because a run that returns only the Realtime instances withdraws every Firestore asset.
func TestDiscover_FirestoreFailureFailsTheRunEvenWithRealtimeInstances(t *testing.T) {
	fake := &fakeAdmin{databases: fakeDatabases(), instances: fakeInstances(), project: fakeProject()}
	fake.collections = errCollections

	source := &Source{timeout: 500 * time.Millisecond}
	_, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id":   "marmot-demo",
		"endpoint":     fake.start(t),
		"disable_auth": true,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing root collections")
}

// A Realtime Database failure must fail the run even when Firestore answered, for the same reason.
func TestDiscover_RealtimeFailureFailsTheRunEvenWithFirestoreDatabases(t *testing.T) {
	fake := &fakeAdmin{databases: fakeDatabases(), instances: nil, project: fakeProject()}

	source := &Source{timeout: 500 * time.Millisecond}
	_, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id":   "marmot-demo",
		"endpoint":     fake.start(t),
		"disable_auth": true,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing Realtime Database instances")
}

// discoverDefault runs discovery of the (default) database with Realtime Database off.
func discoverDefault(t *testing.T, fake *fakeAdmin) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	source := &Source{timeout: 2 * time.Second}
	return source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id":                "marmot-demo",
		"endpoint":                  fake.start(t),
		"disable_auth":              true,
		"databases":                 []any{"(default)"},
		"include_realtime_database": false,
	})
}

// The fake's happy path: orders is catalogued, so the failure tests below fail on the refused call and nothing else.
func TestDiscover_FakeCataloguesTheOrdersCollection(t *testing.T) {
	fake := &fakeAdmin{databases: fakeDatabases(), project: fakeProject(), collections: errSubcollections}
	source := &Source{timeout: 2 * time.Second}
	result, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id": "marmot-demo", "endpoint": fake.start(t), "disable_auth": true,
		"databases": []any{"(default)"}, "include_realtime_database": false, "include_subcollections": false,
	})
	require.NoError(t, err)
	assert.Contains(t, assetsByName(result), collectionName("(default)", "orders"))
}

// A refused subcollection listing fails the run, because the subcollections it would have found would otherwise be withdrawn.
func TestDiscover_SubcollectionListingFailureFailsTheRun(t *testing.T) {
	_, err := discoverDefault(t, &fakeAdmin{databases: fakeDatabases(), project: fakeProject(), collections: errSubcollections})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing subcollections")
}

// A refused document sample fails the run: subcollections are found through the sampled documents, so without them every subcollection would be withdrawn.
func TestDiscover_SamplingFailureFailsTheRun(t *testing.T) {
	_, err := discoverDefault(t, &fakeAdmin{databases: fakeDatabases(), project: fakeProject(), collections: errSampling})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "sampling documents")
}

// A Firestore location the admin API reports unreachable fails the run, because its databases would otherwise be withdrawn.
func TestDiscover_UnreachableFirestoreLocationFailsTheRun(t *testing.T) {
	databases := fakeDatabases()
	databases.Unreachable = []string{"projects/marmot-demo/locations/asia-south2"}
	fake := &fakeAdmin{databases: databases, project: fakeProject()}

	source := &Source{timeout: 2 * time.Second}
	_, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id": "marmot-demo", "endpoint": fake.start(t), "disable_auth": true, "include_realtime_database": false,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "asia-south2")
}
