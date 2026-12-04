package common

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestUpstreamBindingSelectionRecoversFromPolicyFailures(t *testing.T) {
	const first, second = "fixture-primary", "fixture-secondary"
	upstream := &config.UpstreamConfig{
		Name: "fixture", ChannelUID: "policy-channel", BaseURL: "https://provider.example.test",
		APIKeys: []string{first, second},
	}
	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	policy := &autopilot.EndpointAttemptPolicy{
		FilterKeyBindings: func(uid, url string, keys []string) []string {
			require.Equal(t, upstream.ChannelUID, uid)
			require.Equal(t, upstream.BaseURL, url)
			require.NotEmpty(t, keys)
			panic("filter unavailable")
		},
		SortKeyBindings: func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
			panic("sort unavailable")
		},
	}
	fallback := func(*config.UpstreamConfig, map[string]bool) (string, error) {
		return first, errors.New("credential store unavailable")
	}

	selection, key, err := selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream,
		"", nil, nil, "fixture-model", fallback, policy, "Messages", ctx, nil, nil, second)
	require.NoError(t, err)
	require.Equal(t, second, key)
	require.Equal(t, second, selection.APIKey)

	selection, key, err = selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream,
		"", map[string]bool{second: true}, nil, "fixture-model", fallback, policy, "Messages", ctx, nil, nil, second)
	require.NoError(t, err)
	require.Equal(t, first, key)
	require.Equal(t, first, selection.APIKey)

	_, _, err = selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream,
		"", map[string]bool{first: true, second: true}, nil, "fixture-model", fallback, policy, "Messages", ctx, nil, nil, second)
	require.ErrorContains(t, err, upstream.Name)
}

func TestUpstreamBindingSelectionKeepsAutoOrderWhenBaselineFails(t *testing.T) {
	const first, second = "fixture-primary", "fixture-secondary"
	upstream := &config.UpstreamConfig{
		Name: "fixture", ChannelUID: "policy-channel", BaseURL: "https://provider.example.test",
		APIKeys:       []string{first, second},
		APIKeyConfigs: []config.APIKeyConfig{{Key: first, Name: "primary"}, {Key: second, Name: "secondary"}},
	}
	cases := []struct {
		name     string
		baseline func(string, string, []string) ([]string, []autopilot.EndpointCandidate)
	}{
		{
			name: "panic",
			baseline: func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
				panic("baseline unavailable")
			},
		},
		{
			name: "empty result",
			baseline: func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
				return nil, nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
			policy := &autopilot.EndpointAttemptPolicy{
				Mode: autopilot.RoutingModeAuto,
				SortKeyBindings: func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
					return []string{second, first}, nil
				},
				SortKeyBindingsBaseline: tc.baseline,
			}
			selection, key, err := selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream,
				"", nil, nil, "fixture-model", nil, policy, "Messages", ctx, nil, nil, "")
			require.NoError(t, err)
			require.Equal(t, second, key)
			require.Equal(t, second, selection.APIKey)
			require.Equal(t, "secondary", selection.CredentialName)
			diff, ok := httpbridge.Value(ctx, "ccx.public_key_routing_shadow_diff")
			require.True(t, ok)
			require.Equal(t, map[string]string{"actual": second, "baseline": first}, diff)
		})
	}
}
