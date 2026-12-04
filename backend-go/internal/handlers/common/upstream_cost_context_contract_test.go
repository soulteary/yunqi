package common

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestCostContextRetainsPricingAndExchangeSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const configJSON = `{"autopilot":{"costOptimization":{
		"exchangeRateQuotes":[{"sourceAmount":1,"sourceUnit":"USD","targetAmount":3,"targetUnit":"CNY","updatedAt":"2026-01-01T00:00:00Z"}],
		"exchangeRateSnapshot":{"version":41,"usdUnitPrices":{"USD":1,"CNY":0.3333333333333333},"builtAt":"2026-01-01T00:00:00Z"}
	}}}`
	require.NoError(t, os.WriteFile(path, []byte(configJSON), 0o600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Close() })

	payment, credited, inputPrice, outputPrice, manualMultiplier := 12.0, 2.0, 2.5, 8.0, 1.25
	channel := &config.UpstreamConfig{
		ChannelPaymentAmount: &payment, ChannelPaymentCurrency: " CNY ",
		ChannelCreditAmount: &credited, ChannelCreditCurrency: " USD ",
		CostMultiplier: &manualMultiplier,
		ModelCapabilities: map[string]config.UpstreamModelCapability{
			"fixture-model": {Pricing: &config.ModelPricing{InputCacheMissPrice: &inputPrice, OutputPrice: &outputPrice}},
		},
	}
	selection := keypool.Selection{KeyUID: "fixture-uid", Config: config.APIKeyConfig{SourceSubscriptionUID: " fixture-subscription "}}
	cost := buildRequestCostContext(manager, channel, selection, "fixture-model", "fixture-policy")
	assert.Equal(t, "fixture-uid", cost.KeyUID)
	assert.Equal(t, "fixture-subscription", cost.SubscriptionUID)
	assert.Equal(t, "fixture-policy", cost.ConsumptionPolicy)
	assert.EqualValues(t, 41, cost.ExchangeSnapshotVersion)
	require.NotNil(t, cost.ListPricing)
	require.NotNil(t, cost.ListPricing.InputCacheMissPrice)
	require.NotNil(t, cost.ListPricing.OutputPrice)
	assert.Equal(t, inputPrice, *cost.ListPricing.InputCacheMissPrice)
	assert.Equal(t, outputPrice, *cost.ListPricing.OutputPrice)
	assert.Zero(t, cost.ListCostUSD)
	assert.True(t, cost.EffectiveCostAvailable)
	assert.InDelta(t, 2.0, cost.EffectiveCostMultiplier, 1e-9)
	assert.Equal(t, "channel payment/credit conversion", cost.EffectiveCostReason)

	channel.ChannelPaymentCurrency = "FIXTURE_UNKNOWN"
	cost = buildRequestCostContext(manager, channel, selection, "fixture-model", "fixture-policy")
	assert.False(t, cost.EffectiveCostAvailable)
	assert.Zero(t, cost.EffectiveCostMultiplier)
	assert.Contains(t, cost.EffectiveCostReason, "channel conversion unavailable")

	cost = buildRequestCostContext(nil, channel, selection, "fixture-model", "fixture-policy")
	assert.True(t, cost.EffectiveCostAvailable)
	assert.Equal(t, manualMultiplier, cost.EffectiveCostMultiplier)
	assert.Equal(t, "channel cost multiplier", cost.EffectiveCostReason)
}
