package main

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
)

func TestAutopilotRateLimitDiscoveryInitialBounds(t *testing.T) {
	a := newRouteTestApplication(t, false, "production")
	a.cfgManager.ReloadFromMemory(&config.Config{
		AutopilotRouting: config.AutopilotRoutingConfig{
			RateLimitDiscovery: config.RateLimitDiscoveryConfig{
				MinRpm:     11,
				MaxAutoRpm: 23,
			},
		},
	})
	a.wireAutopilotRateLimitDiscovery()

	discoverer := a.autopilotManager.RateLimitDiscoverer()
	if got := discoverer.SeedProbeEstimate("below-minimum", 4, true).RPM; got != 11 {
		t.Errorf("minimum RPM = %d, want 11", got)
	}
	if got := discoverer.SeedProbeEstimate("above-maximum", 40, true).RPM; got != 23 {
		t.Errorf("maximum RPM = %d, want 23", got)
	}
}
