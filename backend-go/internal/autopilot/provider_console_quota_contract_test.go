package autopilot

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestKimiQuotaSnapshotClampsCountersAndRejectsInvalidFields(t *testing.T) {
	asQuota := func(n int64) *kimiJSONInt64 {
		value := kimiJSONInt64(n)
		return &value
	}
	for _, tc := range []struct {
		name          string
		raw           kimiQuotaResponse
		wantUsed      int64
		wantRemaining int64
		wantError     bool
	}{
		{"remaining exceeds limit", kimiQuotaResponse{Limit: asQuota(10), Remaining: asQuota(15)}, 0, 15, false},
		{"used exceeds limit", kimiQuotaResponse{Limit: asQuota(10), Used: asQuota(15)}, 15, 0, false},
		{"remaining takes priority", kimiQuotaResponse{Limit: asQuota(10), Remaining: asQuota(3), Used: asQuota(999)}, 7, 3, false},
		{"missing limit", kimiQuotaResponse{Used: asQuota(3)}, 0, 0, true},
		{"negative limit", kimiQuotaResponse{Limit: asQuota(-10), Used: asQuota(3)}, 0, 0, true},
		{"negative remaining", kimiQuotaResponse{Limit: asQuota(10), Remaining: asQuota(-3)}, 0, 0, true},
		{"negative used", kimiQuotaResponse{Limit: asQuota(10), Used: asQuota(-3)}, 0, 0, true},
		{"missing counters", kimiQuotaResponse{Limit: asQuota(10)}, 0, 0, true},
		{"invalid timestamp", kimiQuotaResponse{Limit: asQuota(10), Used: asQuota(1), ResetTime: "invalid"}, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := kimiQuotaSnapshot(tc.raw)
			if tc.wantError {
				require.Error(t, err)
				require.Equal(t, config.KimiCodeQuotaWindow{}, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantUsed, got.Used)
			require.Equal(t, tc.wantRemaining, got.Remaining)
		})
	}
	two, huge := kimiJSONInt64(2), kimiJSONInt64(math.MaxInt64)
	for unit, want := range map[string]int64{
		"TIME_UNIT_SECOND": 2, " time_unit_minute ": 120,
		"TIME_UNIT_HOUR": 7200, "TIME_UNIT_DAY": 172800,
	} {
		value, err := kimiWindowSeconds(&two, unit)
		require.NoError(t, err)
		require.Equal(t, want, value)
	}
	_, err := kimiWindowSeconds(nil, "TIME_UNIT_SECOND")
	require.Error(t, err)
	_, err = kimiWindowSeconds(&two, "TIME_UNIT_WEEK")
	require.Error(t, err)
	_, err = kimiWindowSeconds(&huge, "TIME_UNIT_DAY")
	require.Error(t, err)
}

func TestKimiConsoleDoesNotTreatUpstreamErrorsAsQuotaSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		canceled    bool
		interrupted bool
		want        string
	}{
		{"unauthorized", http.StatusUnauthorized, "{}", false, false, "HTTP 401"},
		{"service unavailable", http.StatusServiceUnavailable, "{}", false, false, "HTTP 503"},
		{"malformed JSON", http.StatusOK, "{", false, false, "有效 JSON"},
		{"oversized body", http.StatusOK, strings.Repeat("x", maxKimiConsoleResponseBytes+1), false, false, "大小限制"},
		{"truncated body", http.StatusOK, "{}", false, true, "unexpected EOF"},
		{"cancelled context", http.StatusOK, "{}", true, false, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("expected the typed console authorization header")
				}
				if tc.interrupted {
					w.Header().Set("Content-Length", "30")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			client := &KimiConsoleClient{BaseURL: " " + server.URL + "/ ", HTTPClient: server.Client()}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			var got kimiSubscriptionStatsResponse
			err := client.post(ctx, "/local-fixture", "fixture-token", map[string]string{"kind": "usage"}, &got)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "fixture-token")
			require.Nil(t, got.SubscriptionBalance)
		})
	}
}

func TestVolcenginePrimaryBucketPrefersHintOrUsablePersonalPlan(t *testing.T) {
	agent := config.VolcenginePlanBucket{Edition: "personal", Product: volcenginePlanAgent, Tier: "standard", Status: "Running"}
	coding := config.VolcenginePlanBucket{Edition: "personal", Product: volcenginePlanCoding, Tier: "basic", Status: "Expired"}
	team := config.VolcenginePlanBucket{Edition: volcengineEditionTeam, Product: volcenginePlanCoding, Tier: "team", Status: "Running"}
	failed := config.VolcenginePlanBucket{Edition: "personal", Product: volcenginePlanCoding, Error: "fixture unavailable", Status: "Running"}
	for _, tc := range []struct {
		name     string
		buckets  []config.VolcenginePlanBucket
		hint     string
		wantPlan string
		wantTier string
	}{
		{"single usable personal", []config.VolcenginePlanBucket{failed, agent}, "", volcenginePlanAgent, "standard"},
		{"running personal", []config.VolcenginePlanBucket{coding, team, agent}, "", volcenginePlanAgent, "standard"},
		{"explicit plan prefers personal", []config.VolcenginePlanBucket{team, coding, agent}, "coding", volcenginePlanCoding, "basic"},
		{"fallback to team", []config.VolcenginePlanBucket{failed, team}, "", volcenginePlanCoding, "team"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pickVolcenginePrimaryBucket(tc.buckets, tc.hint)
			require.NoError(t, err)
			require.Equal(t, tc.wantPlan, got.Plan)
			require.Equal(t, tc.wantTier, got.Tier)
		})
	}
	otherPersonal := coding
	otherPersonal.Status = "Running"
	_, err := pickVolcenginePrimaryBucket([]config.VolcenginePlanBucket{agent, otherPersonal}, "unrecognized")
	require.Error(t, err)
	_, err = pickVolcenginePrimaryBucket([]config.VolcenginePlanBucket{failed}, "")
	require.Error(t, err)
}
