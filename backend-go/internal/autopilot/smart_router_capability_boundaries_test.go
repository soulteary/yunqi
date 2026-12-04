package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterCandidateCapabilitiesApplyRouteAndModelEvidence(t *testing.T) {
	const model = "fixture-model"
	const other = "fixture-other-model"
	const kind = "messages"
	capabilities := map[string]config.UpstreamModelCapability{
		model: {Capabilities: map[string]bool{"toolCalls": true}},
		other: {Capabilities: map[string]bool{"toolCalls": true}},
	}
	upstream := &config.UpstreamConfig{ChannelUID: "fixture-verified-route"}
	neighbor := &config.UpstreamConfig{ChannelUID: "fixture-unverified-route"}
	verifiedRoute := config.ToolRouteIdentity(upstream, kind)
	oldRoutes, oldModels := verifiedToolCallRoutesLookup, verifiedToolCallModelsLookup
	oldProtocol, oldSeverity := learnedProtocolUnsupportedLookup, learnedSeverityClassUnsupportedLookup
	t.Cleanup(func() {
		verifiedToolCallRoutesLookup, verifiedToolCallModelsLookup = oldRoutes, oldModels
		learnedProtocolUnsupportedLookup, learnedSeverityClassUnsupportedLookup = oldProtocol, oldSeverity
	})
	verifiedToolCallRoutesLookup = func(executionKind string) map[string]bool {
		if executionKind == kind {
			return map[string]bool{verifiedRoute: true}
		}
		return nil
	}
	verifiedToolCallModelsLookup = func(route string) map[string]bool {
		if route == verifiedRoute {
			return map[string]bool{model: true}
		}
		return nil
	}
	learnedProtocolUnsupportedLookup = func(channelUID, executionKind, modelID string) bool {
		return channelUID == upstream.ChannelUID && executionKind == "responses" && modelID == model
	}
	learnedSeverityClassUnsupportedLookup = func(channelUID, modelID string) bool {
		return channelUID == upstream.ChannelUID && modelID == model
	}
	router := &SmartRouter{}
	for _, test := range []struct {
		name        string
		upstream    *config.UpstreamConfig
		kind, model string
		tools       bool
		severity    bool
	}{
		{"reviewed route and model", upstream, kind, model, true, false},
		{"unreviewed model on verified route", upstream, kind, other, false, true},
		{"unreviewed route", neighbor, kind, model, false, true},
		{"different protocol with no verified routes", neighbor, "responses", model, true, true},
		{"observed protocol incompatibility", upstream, "responses", model, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := router.buildChannelEntry(scheduler.ChannelInfo{}, test.upstream, test.kind, test.model, capabilities)
			require.Equal(t, test.tools, entry.SupportsToolCalls)
			require.Equal(t, test.severity, entry.SupportsSeverityClass)
		})
	}
}
