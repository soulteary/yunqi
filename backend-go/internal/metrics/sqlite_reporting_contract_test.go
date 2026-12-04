package metrics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSQLiteMetricsReportsKeepGroupingScopeAndStoredCostSnapshots(t *testing.T) {
	store := historyTestStore(t)
	minute := time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
	const apiType, primaryURL, model = "messages", "https://cost-primary.invalid", "invoice-model"
	principal := PrincipalAttributionID("principal:cost-filter-fixture")
	priced := PersistentRecord{
		Timestamp: minute.Add(time.Second), APIType: apiType, Model: model, BaseURL: primaryURL, MetricsKey: "key-main",
		ProxyKeyMask: "caller-mask", KeyMask: "upstream-mask", PrincipalID: principal, InputTokens: 11, Success: true,
		ExchangeSnapshotVersion: 8, ListCostUSD: 3, EffectiveCostUSD: 2, EffectiveCostAvailable: true,
		EffectiveCostReason: "configured_group_multiplier",
	}
	unavailable := priced
	unavailable.PricingVersionID, unavailable.Timestamp = "unpriced-revision", minute.Add(2*time.Second)
	unavailable.InputTokens, unavailable.EffectiveCostUSD, unavailable.EffectiveCostAvailable = 29, 100, false
	foreign := priced
	foreign.BaseURL, foreign.MetricsKey, foreign.KeyMask, foreign.ProxyKeyMask = "https://cost-sibling.invalid", "key-sibling", "sibling-mask", "other-caller"
	foreign.PrincipalID, foreign.Model = PrincipalAttributionID("principal:unrelated-cost-fixture"), "sibling-model"
	for _, row := range []PersistentRecord{priced, unavailable, foreign} {
		store.AddRecord(row)
	}

	history, err := store.QueryAggregatedHistory(apiType, minute, 60, "", primaryURL)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.EqualValues(t, 2, history[0].TotalRequests)
	require.EqualValues(t, 40, history[0].InputTokens)
	count, err := store.GetRecordCount()
	require.NoError(t, err)
	require.EqualValues(t, 3, count)

	for _, tt := range []struct{ grouping, visible string }{
		{"key", priced.KeyMask},
		{"user", priced.ProxyKeyMask},
		{"", priced.ProxyKeyMask},
		{"principal", principal},
	} {
		t.Run(tt.grouping, func(t *testing.T) {
			summary, err := store.QueryCostReportForPrincipal(apiType, minute, tt.grouping, principal)
			require.NoError(t, err)
			require.Len(t, summary, 1)
			row := summary[0]
			require.Equal(t, tt.visible, row.GroupKey)
			require.EqualValues(t, 2, row.TotalRequests)
			require.EqualValues(t, 6, row.ListCostUSD)
			require.EqualValues(t, 2, row.EffectiveCostUSD)
			require.EqualValues(t, 1, row.EffectivePricedCount)
			require.EqualValues(t, 1, row.EffectiveUnavailableCount)
			require.EqualValues(t, 1, row.ConfiguredMultiplierCount)
			breakdown, err := store.QueryModelCostBreakdownForPrincipal(apiType, minute, tt.grouping, tt.visible, principal)
			require.NoError(t, err)
			require.Len(t, breakdown, 1)
			require.Equal(t, model, breakdown[0].Model)
			require.Equal(t, row.InputTokens, breakdown[0].InputTokens)
		})
	}
	rows, err := store.LoadRecords(minute, apiType)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	for _, row := range rows {
		require.EqualValues(t, 8, row.ExchangeSnapshotVersion)
	}
	badPrincipal := "unvalidated-principal"
	_, err = store.QueryCostReportForPrincipal(apiType, minute, "model", badPrincipal)
	require.ErrorContains(t, err, "invalid principal filter")
	_, err = store.QueryModelCostBreakdownForPrincipal(apiType, minute, "model", model, badPrincipal)
	require.ErrorContains(t, err, "invalid principal filter")
}

func TestClosedSQLiteMetricsStoreReportsUnavailableHistoryAndCircuitState(t *testing.T) {
	store := historyTestStore(t)
	require.NoError(t, store.Close())
	const apiType, key = "messages", "closed-store-fixture"
	since := time.Now().Add(-time.Minute)
	_, err := store.LoadRecords(since, apiType)
	require.ErrorContains(t, err, "database is closed")
	_, err = store.LoadCircuitStates(apiType)
	require.ErrorContains(t, err, "database is closed")
	_, err = store.LoadLatestTimestamps(apiType)
	require.ErrorContains(t, err, "database is closed")
	_, err = store.QueryAggregatedHistory(apiType, since, 60, key, "")
	require.ErrorContains(t, err, "database is closed")
	_, err = store.QueryModelAggregatedHistory(apiType, since, 60, key, "")
	require.ErrorContains(t, err, "database is closed")
	_, err = store.QueryConsumptionPolicyDistribution(apiType, since)
	require.ErrorContains(t, err, "database is closed")
	_, err = store.QueryCostReport(apiType, since, "user")
	require.ErrorContains(t, err, "database is closed")
	_, err = store.QueryModelCostBreakdown(apiType, since, "user", "fixture")
	require.ErrorContains(t, err, "database is closed")
	_, err = store.DeleteRecordsByMetricsKeys([]string{key}, apiType)
	require.ErrorContains(t, err, "database is closed")
	_, err = store.DeleteCircuitStatesByMetricsKeys([]string{key}, apiType)
	require.ErrorContains(t, err, "database is closed")
	require.NoError(t, store.Close())
}
