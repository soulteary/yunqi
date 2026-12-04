package metrics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSQLiteModelHistoryAndPolicyDistributionKeepScope(t *testing.T) {
	store := historyTestStore(t)
	minute := time.Now().Add(-time.Hour).Truncate(time.Minute)
	const apiType, baseURL, key = "responses", "https://primary.invalid", "fixture-metrics-key"
	first := PersistentRecord{
		Timestamp: minute.Add(time.Second), APIType: apiType, BaseURL: baseURL, MetricsKey: key,
		Model: "model-a", ChannelUID: "channel-a", ConsumptionPolicy: "configured",
		Success: true, InputTokens: 12, OutputTokens: 5, CacheReadTokens: 7,
	}
	second := first
	second.Timestamp, second.Success, second.InputTokens = minute.Add(10*time.Second), false, 2
	second.ConsumptionPolicy = ""
	otherEndpoint := first
	otherEndpoint.Model, otherEndpoint.BaseURL, otherEndpoint.ChannelUID = "model-b", "https://sibling.invalid", "channel-b"
	otherKey := first
	otherKey.Model, otherKey.MetricsKey, otherKey.ChannelUID = "model-c", "another-key", "channel-c"
	unnamed := first
	unnamed.Model, unnamed.ChannelUID = "", ""
	old := first
	old.Timestamp = minute.Add(-time.Second)
	otherProtocol := first
	otherProtocol.APIType = "chat"
	for _, row := range []PersistentRecord{first, second, otherEndpoint, otherKey, unnamed, old, otherProtocol} {
		store.AddRecord(row)
	}

	buckets, err := store.QueryModelAggregatedHistory(apiType, minute, 60, key, baseURL)
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	bucket := buckets[0]
	require.Equal(t, "model-a", bucket.Model)
	require.True(t, minute.Equal(bucket.Timestamp))
	require.EqualValues(t, 2, bucket.TotalRequests)
	require.EqualValues(t, 1, bucket.SuccessCount)
	require.EqualValues(t, 14, bucket.InputTokens)
	require.EqualValues(t, 10, bucket.OutputTokens)
	require.EqualValues(t, 14, bucket.CacheReadTokens)
	unscoped, err := store.QueryModelAggregatedHistory(apiType, minute, 60, "", "")
	require.NoError(t, err)
	require.Len(t, unscoped, 3)
	require.Equal(t, "model-b", unscoped[1].Model)
	require.Equal(t, "model-c", unscoped[2].Model)

	policies, err := store.QueryConsumptionPolicyDistribution(apiType, minute)
	require.NoError(t, err)
	require.Equal(t, ConsumptionPolicyDistribution{
		"channel-a": {"configured": 1, "": 1},
		"channel-b": {"configured": 1},
		"channel-c": {"configured": 1},
	}, policies)
}

func TestSQLiteCostQueriesShareInclusivePrincipalWindow(t *testing.T) {
	store := historyTestStore(t)
	lower := time.Now().Add(-time.Minute).Truncate(time.Second)
	upper := lower.Add(10 * time.Second)
	principal := PrincipalAttributionID("principal:fixture-account")
	other := PrincipalAttributionID("principal:fixture-unrelated")
	const apiType, model = "responses", "fixture-model"
	for _, row := range []struct {
		when      time.Time
		principal string
		count     int64
	}{
		{lower.Add(-time.Second), principal, 100},
		{lower, principal, 3},
		{upper, principal, 5},
		{upper.Add(time.Second), principal, 200},
		{lower, other, 400},
	} {
		store.AddRecord(PersistentRecord{
			Timestamp: row.when, APIType: apiType, PrincipalID: row.principal, Model: model,
			ProxyKeyMask: "fixture-mask", InputTokens: row.count, ListCostUSD: float64(row.count),
		})
	}
	summary, err := store.QueryCostReportInRange(apiType, lower, upper, "model", principal)
	require.NoError(t, err)
	require.Len(t, summary, 1)
	require.Equal(t, model, summary[0].GroupKey)
	require.EqualValues(t, 2, summary[0].TotalRequests)
	require.EqualValues(t, 8, summary[0].InputTokens)
	require.Equal(t, 8.0, summary[0].ListCostUSD)
	breakdown, err := store.QueryModelCostBreakdownInRange(apiType, lower, upper, "model", model, principal)
	require.NoError(t, err)
	require.Len(t, breakdown, 1)
	require.Equal(t, model, breakdown[0].Model)
	require.Equal(t, summary[0].InputTokens, breakdown[0].InputTokens)
	_, err = store.QueryCostReportInRange(apiType, lower, time.Time{}, "model", principal)
	require.Error(t, err)
	_, err = store.QueryModelCostBreakdownInRange(apiType, lower, upper, "model", model, "invalid-attribution")
	require.Error(t, err)
}
