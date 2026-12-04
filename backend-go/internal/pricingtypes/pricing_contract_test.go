package pricingtypes

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPricingValidationPreservesExplicitZeroAndRejectsInvalidRules(t *testing.T) {
	zero, price, negative, nan, infinite := 0.0, 1.25, -0.01, math.NaN(), math.Inf(1)
	require.NoError(t, Validate(nil))
	require.NoError(t, Validate(&Pricing{
		InputCacheHitPrice: &zero, OutputPrice: &price,
		Tiers:       []Tier{{InputTokensAbove: 128, InputTokensUpTo: 256, CacheCreation1hPrice: &zero}},
		ImagePrices: []ImagePriceRule{{Quality: "high", Size: "1024x1024", Price: &zero}, {Price: &price}},
	}))

	for _, test := range []struct {
		name    string
		pricing Pricing
		want    string
	}{
		{"too many tiers", Pricing{Tiers: make([]Tier, 129)}, "rule limit"},
		{"too many image prices", Pricing{ImagePrices: make([]ImagePriceRule, 65)}, "rule limit"},
		{"nonfinite rate", Pricing{InputCacheHitPrice: &nan}, "finite nonnegative"},
		{"infinite rate", Pricing{ReasoningOutputPrice: &infinite}, "finite nonnegative"},
		{"negative cache rate", Pricing{CacheCreation5mPrice: &negative}, "finite nonnegative"},
		{"inverted tier", Pricing{Tiers: []Tier{{InputTokensAbove: 300, InputTokensUpTo: 300}}}, "invalid pricing tier"},
		{"negative tier boundary", Pricing{Tiers: []Tier{{InputTokensAbove: -1}}}, "invalid pricing tier"},
		{"nonfinite tier rate", Pricing{Tiers: []Tier{{ReasoningOutputPrice: &infinite}}}, "invalid pricing tier"},
		{"missing image price", Pricing{ImagePrices: []ImagePriceRule{{Quality: "standard"}}}, "invalid image pricing rule"},
		{"negative image price", Pricing{ImagePrices: []ImagePriceRule{{Price: &negative}}}, "invalid image pricing rule"},
		{"invalid image dimension", Pricing{ImagePrices: []ImagePriceRule{{Size: "1x1 / 2x2", Price: &price}}}, "invalid image pricing rule"},
		{"oversized dimension", Pricing{ImagePrices: []ImagePriceRule{{Quality: strings.Repeat("a", 65), Price: &price}}}, "invalid image pricing rule"},
		{"duplicate normalized rule", Pricing{ImagePrices: []ImagePriceRule{{Quality: "HIGH", Size: "1X1", Price: &price}, {Quality: "high", Size: "1x1", Price: &zero}}}, "duplicate image pricing rule"},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.ErrorContains(t, Validate(&test.pricing), test.want)
		})
	}
}

func TestPricingSnapshotVersionTracksContentAndCopiesRules(t *testing.T) {
	zero, price := 0.0, 1.25
	input := &Pricing{
		VersionID: "caller-supplied", Currency: "USD", OutputPrice: &price,
		Tiers:       []Tier{{InputTokensAbove: 64, InputCacheHitPrice: &zero}},
		ImagePrices: []ImagePriceRule{{Quality: "standard", Price: &zero}},
	}
	initial := VersionID(input)
	require.True(t, strings.HasPrefix(initial, "pricing_"))
	require.NotEqual(t, input.VersionID, initial)
	input.VersionID = "another-supplied-id"
	require.Equal(t, initial, VersionID(input))

	snapshot := Snapshot(input)
	require.NotNil(t, snapshot)
	require.Equal(t, initial, snapshot.VersionID)
	require.NotNil(t, snapshot.Tiers[0].InputCacheHitPrice)
	require.Zero(t, *snapshot.Tiers[0].InputCacheHitPrice)
	*snapshot.OutputPrice = 4
	*snapshot.Tiers[0].InputCacheHitPrice = 5
	snapshot.ImagePrices[0].Quality = "high"
	require.Equal(t, 1.25, *input.OutputPrice)
	require.Zero(t, *input.Tiers[0].InputCacheHitPrice)
	require.Equal(t, "standard", input.ImagePrices[0].Quality)
	require.Equal(t, initial, VersionID(input))
	require.NotEqual(t, initial, VersionID(snapshot))

	infinite := math.Inf(1)
	require.Empty(t, VersionID(nil))
	require.Empty(t, VersionID(&Pricing{OutputPrice: &infinite}))
	require.Nil(t, Snapshot(nil))
	require.Nil(t, Snapshot(&Pricing{OutputPrice: &infinite}))
}
