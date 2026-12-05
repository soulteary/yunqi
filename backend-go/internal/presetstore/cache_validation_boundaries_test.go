package presetstore

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPresetCacheRejectsMissingSidecarAndMalformedBundles(t *testing.T) {
	for _, test := range []struct {
		name, body, message string
		sidecar             bool
	}{
		{name: "missing digest", body: "{}", message: "读取缓存 SHA256"},
		{name: "malformed JSON with matching digest", body: "{", sidecar: true, message: "解析缓存 bundle"},
		{name: "invalid bundle with matching digest", body: "{}", sidecar: true, message: "校验缓存 bundle"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, bundleFileName), []byte(test.body), 0600))
			if test.sidecar {
				require.NoError(t, os.WriteFile(filepath.Join(dir, shaFileName), []byte(sha256Hex([]byte(test.body))), 0600))
			}
			bundle, err := LoadCache(dir)
			require.ErrorContains(t, err, test.message)
			require.Nil(t, bundle)
		})
	}
}

func TestPresetCacheKeepsExistingBundleWhenReplacementCannotBeEncoded(t *testing.T) {
	active := validBundle()
	dir := t.TempDir()
	require.NoError(t, SaveCache(dir, active))
	replacement := cloneBundle(active)
	replacement.ChannelPresets = validChannelPresetsPreset()
	replacement.ChannelPresets.Collections["metadata"] = json.RawMessage("{")
	require.ErrorContains(t, SaveCache(dir, replacement), "序列化缓存 bundle")
	restored, err := LoadCache(dir)
	require.NoError(t, err)
	require.Equal(t, active, restored)
}

func TestPresetModelRegistryRejectsInvalidBenchmarkEvidence(t *testing.T) {
	for _, test := range []struct {
		name, field string
		edit        func(*ModelBenchmarkEvidencePreset)
	}{
		{"missing source model", "sourceModel", func(e *ModelBenchmarkEvidencePreset) { e.SourceModel = " " }},
		{"negative raw value", "rawValue", func(e *ModelBenchmarkEvidencePreset) { e.RawValue = -0.25 }},
		{"out-of-range uncertainty", "uncertainty", func(e *ModelBenchmarkEvidencePreset) { e.Uncertainty = 1.25 }},
		{"out-of-range percentile", "cohortPercentile", func(e *ModelBenchmarkEvidencePreset) { e.CohortPercentile = -0.25 }},
		{"missing task count", "taskCount", func(e *ModelBenchmarkEvidencePreset) { e.TaskCount = 0 }},
		{"non-HTTPS source", "sourceUrl", func(e *ModelBenchmarkEvidencePreset) { e.SourceURL = "http://fixture.invalid/report" }},
		{"malformed capture date", "capturedAt", func(e *ModelBenchmarkEvidencePreset) { e.CapturedAt = "2026-02-30" }},
		{"non-finite cost", "costUsd", func(e *ModelBenchmarkEvidencePreset) { e.CostUSD = floatPtr(math.NaN()) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bundle := validBundle()
			evidence := ModelBenchmarkEvidencePreset{
				Benchmark: "fixture-benchmark", BenchmarkVersion: "fixture-version", SourceModel: "fixture-model",
				Domain: "fixture-domain", Metric: "accuracy", RawValue: 71, Uncertainty: 0.1, CohortPercentile: 0.6,
				TaskCount: 13, CohortSize: 7, Effort: "medium", SelectionBasis: "reported",
				SourceURL: "https://fixture.invalid/report", CapturedAt: "2026-11-25",
			}
			bundle.ModelRegistry = &ModelRegistryPreset{
				BenchmarkProfiles: []ModelBenchmarkProfilePreset{{
					Patterns: []string{"fixture-model"}, CanonicalModel: "fixture-model", OverallScore: 70,
					BenchmarkEvidence: []ModelBenchmarkEvidencePreset{evidence}, Sources: []string{"https://fixture.invalid/report"},
					VerifiedAt: "2026-11-25", Lane: "verified", SharedResults: 1, ComparableCategories: 1, TotalCategories: 1,
				}},
			}
			require.NoError(t, Validate(bundle))
			test.edit(&bundle.ModelRegistry.BenchmarkProfiles[0].BenchmarkEvidence[0])
			require.ErrorContains(t, Validate(bundle), test.field)
		})
	}
}

func TestPresetReviewKeepsPricedBundleWhenProposalCannotBeSaved(t *testing.T) {
	active := pricedTestBundle("2026.07.10-1", 1)
	candidate := pricedTestBundle("2026.07.10-2", 3)
	server := newPresetTestServer(t, candidate, presetTestServerOptions{})
	t.Cleanup(server.Close)
	updater := NewPresetUpdater(NewPresetStore(active), UpdaterConfig{
		IndexURL: server.URL + "/index.json", AllowInsecureForTesting: true,
	})
	require.ErrorContains(t, updater.CheckOnce(t.Context()), "require a durable preset cache directory")
	require.Nil(t, updater.PriceReviewState().Pending)
	require.Equal(t, active.DataVersion, updater.store.DataVersion())
}

func TestPresetUpdaterReportsMalformedSourceConfiguration(t *testing.T) {
	for _, test := range []struct {
		name, url, message string
	}{
		{name: "missing index URL", url: "", message: "indexURL"},
		{name: "invalid index URL", url: "https://fixture.invalid/%zz", message: "非法 URL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			updater := NewPresetUpdater(NewPresetStore(validBundle()), UpdaterConfig{IndexURL: test.url})
			require.ErrorContains(t, updater.CheckOnce(t.Context()), test.message)
			require.Equal(t, "source_check_failed", updater.Status().LastError)
			require.False(t, updater.Status().Checking)
			require.Nil(t, updater.Status().LastSuccessAt)
		})
	}
}

func TestPresetUpdaterPropagatesResponseReadErrors(t *testing.T) {
	const indexURL = "https://fixture.invalid/index.json"
	readError := errors.New("fixture response interrupted")
	updater := NewPresetUpdater(NewPresetStore(validBundle()), UpdaterConfig{
		IndexURL: indexURL, HTTPClient: &http.Client{Transport: presetReloadTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: presetReadFailure{readError}}, nil
		})},
	})
	require.ErrorIs(t, updater.CheckOnce(t.Context()), readError)
	require.Equal(t, "source_check_failed", updater.Status().LastError)
}

type presetReadFailure struct{ err error }

func (r presetReadFailure) Read([]byte) (int, error) { return 0, r.err }
func (presetReadFailure) Close() error               { return nil }
