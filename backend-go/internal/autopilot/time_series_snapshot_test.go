package autopilot

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTimeBucketStoreReturnsDetachedSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const endpoint = "fixture-endpoint"
		store := NewTimeBucketStore()
		store.Record(endpoint, 1, "fixture-key", true, 40)
		first := store.GetBuckets(endpoint, 1)
		require.Len(t, first, 1)
		require.Equal(t, 1, first[0].RequestCount)

		store.Record(endpoint, 1, "fixture-key", false, 60)
		require.Equal(t, 1, first[0].RequestCount)
		require.EqualValues(t, 40, first[0].P95LatencyMs)
		first[0].SuccessCount = 0
		first[0].MetricsKey = "changed caller copy"

		latest := store.GetBuckets(endpoint, 1)
		require.Len(t, latest, 1)
		require.Equal(t, 2, latest[0].RequestCount)
		require.Equal(t, 1, latest[0].SuccessCount)
		require.Equal(t, "fixture-key", latest[0].MetricsKey)
		require.EqualValues(t, 60, latest[0].P95LatencyMs)
	})
}

func TestTimeBucketStoreReturnsRecentBucketsAfterRingWraps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const endpoint = "fixture-endpoint"
		store := NewTimeBucketStore()
		start := alignToBucket(time.Now())
		for i := range maxBuckets + 3 {
			store.Record(endpoint, 1, "fixture-key", true, int64(i))
			time.Sleep(bucketSize)
		}
		require.Nil(t, store.GetBuckets(endpoint, 0))
		recent := store.GetBuckets(endpoint, 2)
		require.Len(t, recent, 2)
		require.Equal(t, start.Add(time.Duration(maxBuckets+1)*bucketSize), recent[0].BucketStart)
		require.Equal(t, start.Add(time.Duration(maxBuckets+2)*bucketSize), recent[1].BucketStart)
		require.EqualValues(t, maxBuckets+2, recent[1].P95LatencyMs)
		retained := store.GetBuckets(endpoint, maxBuckets+4)
		require.Len(t, retained, maxBuckets)
		require.Equal(t, start.Add(3*bucketSize), retained[0].BucketStart)
		require.Equal(t, *recent[1], *retained[len(retained)-1])
	})
}
