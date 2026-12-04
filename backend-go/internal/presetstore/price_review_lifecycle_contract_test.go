package presetstore

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/pricingtypes"
	"github.com/stretchr/testify/require"
)

func TestPriceReviewWithdrawsObsoleteProposalWhenSourceRestoresActivePrices(t *testing.T) {
	before := pricedTestBundle("2026.07.10-1", 1)
	proposal := pricedTestBundle("2026.07.10-3", 4)
	store := NewPresetStore(before)
	cache := t.TempDir()
	updater := NewPresetUpdater(store, UpdaterConfig{CacheDir: cache})
	index := &PresetIndex{DataVersion: proposal.DataVersion}
	staged, err := updater.stagePriceReview(proposal, index, []byte("proposal-source"), false)
	require.NoError(t, err)
	require.True(t, staged)
	original := updater.PriceReviewState().Pending
	require.NotNil(t, original)
	staged, err = updater.stagePriceReview(proposal, index, []byte("proposal-source"), false)
	require.NoError(t, err)
	require.True(t, staged)
	require.Equal(t, original.ReviewID, updater.PriceReviewState().Pending.ReviewID)

	older := pricedTestBundle("2026.07.10-2", 1)
	staged, err = updater.stagePriceReview(older, &PresetIndex{DataVersion: older.DataVersion}, nil, false)
	require.NoError(t, err)
	require.False(t, staged)
	require.Equal(t, original.ReviewID, updater.PriceReviewState().Pending.ReviewID)

	restored := pricedTestBundle("2026.07.10-4", 1)
	staged, err = updater.stagePriceReview(restored, &PresetIndex{DataVersion: restored.DataVersion}, nil, false)
	require.NoError(t, err)
	require.False(t, staged)
	require.Nil(t, updater.PriceReviewState().Pending)
	require.Equal(t, before.DataVersion, store.DataVersion())
	restarted := NewPresetUpdater(NewPresetStore(before), UpdaterConfig{CacheDir: cache})
	require.NoError(t, restarted.loadPriceDisk())
	require.Nil(t, restarted.PriceReviewState().Pending)
}

func TestPriceReviewCacheRejectsInvalidReceiptsAndSnapshots(t *testing.T) {
	for _, fixture := range []struct {
		name    string
		payload []byte
		want    string
	}{
		{"broken JSON", []byte(`{`), "invalid price review cache"},
		{"unsupported version", []byte(`{"schemaVersion":2}`), "unsupported price review cache version"},
		{"missing approved bundle", []byte(`{"schemaVersion":1,"approvedBundleHash":"missing"}`), "approved pricing snapshot missing from history"},
		{"incomplete automatic receipt", []byte(`{"schemaVersion":1,"cachedSource":{"bundleHash":"incomplete"}}`), "invalid automatic source receipt"},
		{"incomplete pending proposal", []byte(`{"schemaVersion":1,"pending":{"sourceIndex":{"dataVersion":"2026.07.10-2"}}}`), "pending price source version mismatch"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			cache := t.TempDir()
			before := pricedTestBundle("2026.07.10-1", 1)
			store := NewPresetStore(before)
			updater := NewPresetUpdater(store, UpdaterConfig{CacheDir: cache})
			require.NoError(t, os.WriteFile(filepath.Join(cache, priceReviewFile), fixture.payload, 0600))
			require.ErrorContains(t, updater.LoadCacheAtStartup(), fixture.want)
			require.Equal(t, before.DataVersion, store.DataVersion())
			require.Nil(t, updater.PriceReviewState().Pending)
		})
	}
}

func TestPriceReviewAnomaliesIncludeStructuralAndNumericalChanges(t *testing.T) {
	base := &pricingtypes.Pricing{
		Currency: "USD", Unit: "per_million_tokens", VersionID: "before", InputCacheMissPrice: floatPtr(2),
		OutputPrice: floatPtr(0), Tiers: []pricingtypes.Tier{{InputTokensAbove: 1000, OutputPrice: floatPtr(4)}},
	}
	for _, test := range []struct {
		name   string
		mutate func(*pricingtypes.Pricing)
		want   []string
	}{
		{"metadata only", func(p *pricingtypes.Pricing) { p.VersionID = "after" }, nil},
		{"within threshold", func(p *pricingtypes.Pricing) { p.InputCacheMissPrice = floatPtr(2.5) }, nil},
		{"leaves zero price", func(p *pricingtypes.Pricing) { p.OutputPrice = floatPtr(0.1) }, []string{"price_jump_or_dimension_change"}},
		{"tier removed", func(p *pricingtypes.Pricing) { p.Tiers = nil }, []string{"price_jump_or_dimension_change"}},
		{"tier threshold changes", func(p *pricingtypes.Pricing) { p.Tiers[0].InputTokensAbove = 2000 }, []string{"price_jump_or_dimension_change"}},
		{"currency changed", func(p *pricingtypes.Pricing) { p.Currency = "EUR" }, []string{"unit_or_currency_changed"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := *base
			next.Tiers = append([]pricingtypes.Tier(nil), base.Tiers...)
			test.mutate(&next)
			require.Equal(t, test.want, priceAnomaly(base, &next, 50))
		})
	}
}

func TestTrustedPricingKeysRejectInvalidConfiguration(t *testing.T) {
	keys, err := ParseTrustedPricingKeys("  ")
	require.NoError(t, err)
	require.Empty(t, keys)
	public := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	encoded := base64.StdEncoding.EncodeToString(public)
	valid, err := json.Marshal(map[string]string{"fixture": encoded})
	require.NoError(t, err)
	keys, err = ParseTrustedPricingKeys(string(valid))
	require.NoError(t, err)
	require.Equal(t, public, keys["fixture"])
	for _, settings := range []map[string]string{{"fixture": "not-base64"}, {"fixture": "AA=="}, {"": encoded}, {strings.Repeat("a", 65): encoded}} {
		input, err := json.Marshal(settings)
		require.NoError(t, err)
		keys, err := ParseTrustedPricingKeys(string(input))
		require.Error(t, err)
		require.Empty(t, keys)
	}
	_, err = ParseTrustedPricingKeys("null")
	require.Error(t, err)
}
