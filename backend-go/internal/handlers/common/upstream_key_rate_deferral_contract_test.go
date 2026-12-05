package common

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestUpstreamKeySelectionUsesDeferredCredentialOnlyAsLastCandidate(t *testing.T) {
	const first, second = "fixture-cooled", "fixture-available"
	upstream := config.UpstreamConfig{
		Name: "fixture", ChannelUID: "selection-cooldown", BaseURL: "https://provider.example.test", ServiceType: "claude",
		APIKeys: []string{first, second},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: first, Name: "cooled", QuotaGroup: "cooled-scope", Weight: 5},
			{Key: second, Name: "available", QuotaGroup: "available-scope", Weight: 1},
		},
	}
	_, sch, _, cleanup := newTestFailoverDependencies(t, upstream)
	t.Cleanup(cleanup)
	manager := ratelimit.NewManager()
	t.Cleanup(manager.Stop)
	sch.SetRateLimitManager(manager)
	cooled := upstream.APIKeyConfigs[0]
	scope := keypool.LimiterScopeFor(first, cooled)
	manager.GetOrCreateScoped("Messages", 0, scope, keypool.ConfigForCandidate(upstream, cooled)).SetCooldown(time.Now().Add(time.Minute))
	ordered := &autopilot.EndpointAttemptPolicy{
		SortKeyBindings: func(_, _ string, keys []string) ([]string, []autopilot.EndpointCandidate) { return keys, nil },
	}
	for _, tc := range []struct {
		name   string
		policy *autopilot.EndpointAttemptPolicy
	}{
		{"direct", nil}, {"bound", ordered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
			_, key, err := selectAttemptAPIKeyFiltered(sch, scheduler.ChannelKindMessages, 0, &upstream, "",
				nil, nil, "fixture-model", nil, tc.policy, "Messages", ctx, nil, nil, "")
			require.NoError(t, err)
			require.Equal(t, second, key)
			selected, key, err := selectAttemptAPIKeyFiltered(sch, scheduler.ChannelKindMessages, 0, &upstream, "",
				map[string]bool{second: true}, nil, "fixture-model", nil, tc.policy, "Messages", ctx, nil, nil, "")
			require.NoError(t, err)
			require.Equal(t, first, key)
			require.Equal(t, scope, selected.LimiterScope)
		})
	}
}
