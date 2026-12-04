package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterChoosesStrongestActiveDomainEvidenceWithinProtocol(t *testing.T) {
	const route, model = "fixture-route", "fixture-domain-model"
	const domain = TaskDomainCoding
	profiles := map[string]*ModelProfile{
		"a": {ChannelUID: route, ModelID: model, ChannelKind: "messages", MetricsKey: "first", ModelFamily: ModelFamilyClaude,
			TaskDomainStrengths: map[TaskDomain]float64{domain: 0.71}, ProviderQualityScore: 0.8, ProviderQualityConfidence: 0.4},
		"b": {ChannelUID: route, ModelID: model, ChannelKind: "messages", MetricsKey: "second", ModelFamily: ModelFamilyClaude,
			TaskDomainStrengths: map[TaskDomain]float64{domain: 0.83}, ProviderQualityScore: 0.6, ProviderQualityConfidence: 0.9},
		"c": {ChannelUID: route, ModelID: model, ChannelKind: "chat", MetricsKey: "other-protocol", ModelFamily: ModelFamilyClaude,
			TaskDomainStrengths: map[TaskDomain]float64{domain: 0.99}},
		"d": {ChannelUID: route, ModelID: "another-model", ChannelKind: "messages", MetricsKey: "other-model", ModelFamily: ModelFamilyClaude,
			TaskDomainStrengths: map[TaskDomain]float64{domain: 0.99}},
	}
	router := &SmartRouter{modelProfileStore: &ModelProfileStore{cache: profiles}}
	entry := router.buildChannelEntry(scheduler.ChannelInfo{}, &config.UpstreamConfig{ChannelUID: route}, "messages", model, nil)
	require.Len(t, entry.DomainProfiles, 2)
	require.Equal(t, "first", entry.DomainProfiles[0].MetricsKey)
	require.Equal(t, "second", entry.DomainProfiles[1].MetricsKey)
	applyDomainStrength(&entry, domain)
	require.Equal(t, 0.83, entry.ScoringCandidate.DomainStrengthScore)
	require.Equal(t, "endpoint_override", entry.ScoringCandidate.DomainEvidence.Source)
	require.Equal(t, 0.6, entry.ScoringCandidate.ProviderQualityScore)
	require.Equal(t, 0.9, entry.ScoringCandidate.ProviderQualityConfidence)
}

func TestSmartRouterNearTieHealthPreferencePreservesLargeScoreDifferences(t *testing.T) {
	const model = "fixture-exact"
	entries := []scoredChannelEntry{
		nearTieTestEntry("higher", 20, "native", model, "", HealthStateLimited),
		nearTieTestEntry("unknown", 9.0, "native", model, "", HealthStateUnknown),
		nearTieTestEntry("degraded", 8.99, "native", model, "", HealthStateDegraded),
		nearTieTestEntry("dead", 8.98, "native", model, "", HealthStateDead),
		nearTieTestEntry("healthy", 8.97, "native", model, "", HealthStateHealthy),
	}
	require.True(t, sortScoredChannelEntries(entries, model))
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.entry.ChannelUID)
	}
	require.Equal(t, []string{"higher", "healthy", "degraded", "unknown", "dead"}, got)
}

func TestSmartRouterLogicalGroupsPreserveRankingAndBackfillDisplayName(t *testing.T) {
	physical := RoutingPlanCandidate{ChannelUID: "standalone", Score: 8, Selected: true}
	require.Nil(t, groupCandidatesByLogical(nil))
	require.Nil(t, groupCandidatesByLogical([]RoutingPlanCandidate{physical}))
	groups := groupCandidatesByLogical([]RoutingPlanCandidate{
		{ChannelUID: "first", LogicalChannelUID: "shared", Score: 10, Selected: true},
		physical,
		{ChannelUID: "second", LogicalChannelUID: "shared", LogicalChannelName: "Account", Score: 7},
	})
	require.Len(t, groups, 2)
	require.Equal(t, "Account", groups[0].LogicalChannelName)
	require.Equal(t, []string{"first", "second"}, groups[0].ChannelUIDs)
	require.Equal(t, "first", groups[0].BestChannelUID)
	require.Equal(t, 10.0, groups[0].BestScore)
	require.Equal(t, 1, groups[0].SelectedCount)
	require.Equal(t, 2, groups[0].TotalCount)
	require.Equal(t, []string{"standalone"}, groups[1].ChannelUIDs)
}
