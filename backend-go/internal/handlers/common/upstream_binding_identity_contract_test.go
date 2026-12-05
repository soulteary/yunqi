package common

import (
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestEndpointPolicySelectionRetainsCredentialIdentityAcrossQuotaFallback(t *testing.T) {
	upstream := &config.UpstreamConfig{
		Name: "fixture", ChannelUID: "fixture-channel", BaseURL: "https://provider.example.test",
		APIKeys: []string{"fixture-primary", "fixture-secondary"},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: "fixture-primary", KeyUID: "fixture-primary-id", Name: "primary", QuotaGroup: "primary-group"},
			{Key: "fixture-secondary", KeyUID: "fixture-secondary-id", Name: "secondary", QuotaGroup: "secondary-group"},
		},
	}
	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	policy := &autopilot.EndpointAttemptPolicy{
		SortKeyBindings: func(_, _ string, keys []string) ([]string, []autopilot.EndpointCandidate) {
			require.ElementsMatch(t, upstream.APIKeys, keys)
			return []string{"fixture-secondary", "fixture-primary"}, nil
		},
	}
	for _, tc := range []struct {
		name, group, key, uid string
	}{
		{"pinned key", "", "fixture-primary", "fixture-primary-id"},
		{"quota group fallback", "primary-group", "fixture-secondary", "fixture-secondary-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failedQuota := map[string]bool{tc.group: tc.group != ""}
			selected, key, err := selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream,
				"", nil, failedQuota, "fixture-model", nil, policy, "Messages", ctx, nil, nil, "fixture-primary")
			require.NoError(t, err)
			require.Equal(t, tc.key, key)
			require.Equal(t, tc.key, selected.APIKey)
			require.Equal(t, tc.uid, selected.Config.KeyUID)
			require.Equal(t, tc.uid, selected.KeyUID)
		})
	}
}
