package presetstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPriceReviewRestartRejectsMalformedHistoryAndPendingFingerprint(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(*priceReviewDisk)
	}{
		{"history over limit", "history limit exceeded", func(d *priceReviewDisk) { d.History = make([]priceHistory, 11) }},
		{"inconsistent version", "price history version mismatch", func(d *priceReviewDisk) {
			d.History = []priceHistory{{Bundle: validBundle(), Revision: PriceRevision{VersionID: "invalid"}}}
		}},
		{"invalid pending bundle", "invalid pending price bundle", func(d *priceReviewDisk) {
			d.Pending.Bundle.SchemaVersion = CurrentSchemaVersion + 1
		}},
		{"invalid pending fingerprint", "pending pricing fingerprint mismatch", func(d *priceReviewDisk) {
			d.Pending.Proposal.AfterVersion = "invalid"
		}},
		{"pending change limit", "proposal limit exceeded", func(d *priceReviewDisk) {
			d.Pending.Proposal.ChangeCount = maxPriceChangeCount + 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewPresetStore(validBundle())
			active := store.DataVersion()
			bundle := pricedTestBundle("2026.07.10-2", 2)
			version, err := pricingVersion(bundle)
			if err != nil {
				t.Fatal(err)
			}
			state := priceReviewDisk{SchemaVersion: 1, Pending: &pricePending{
				Bundle: bundle, SourceIndex: &PresetIndex{DataVersion: bundle.DataVersion},
				Proposal: PriceProposal{AfterVersion: version},
			}}
			tc.edit(&state)
			cache := t.TempDir()
			if err := os.WriteFile(filepath.Join(cache, priceReviewFile), mustJSON(t, state), 0600); err != nil {
				t.Fatal(err)
			}
			updater := NewPresetUpdater(store, UpdaterConfig{CacheDir: cache})
			if err := updater.LoadCacheAtStartup(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadCacheAtStartup() = %v, want %q", err, tc.want)
			}
			if store.DataVersion() != active || updater.PriceReviewState().Pending != nil {
				t.Fatal("restart applied invalid cached pricing state")
			}
		})
	}
}
