package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
)

func TestDiscoveryProtocolProbeBacksOffForTransient429(t *testing.T) {
	for _, test := range []struct {
		name        string
		statuses    []int
		body        string
		wantDelays  []time.Duration
		want        DiscoveryRateLimitResult
		wantSuccess bool
	}{
		{"recovers", []int{429, 200}, `{"error":{"type":"rate_limit_error","message":"slow down"}}`, []time.Duration{15 * time.Second}, DiscoveryRateLimitResult{InitialRPM: 8, EffectiveRPM: 4, RateLimited: true, RateLimitedCount: 1}, true},
		{"exhausts retries", []int{429, 429, 429}, `{"error":{"type":"rate_limit_error","message":"slow down"}}`, []time.Duration{15 * time.Second, 30 * time.Second}, DiscoveryRateLimitResult{InitialRPM: 8, EffectiveRPM: 1, RateLimited: true, RateLimitedCount: 3}, false},
		{"insufficient quota", []int{429}, `{"error":{"type":"insufficient_quota","message":"insufficient balance"}}`, nil, DiscoveryRateLimitResult{InitialRPM: 8, EffectiveRPM: 8}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, attempts := discoveryProbePacingServer(t, test.statuses, test.body)
			channel := &config.UpstreamConfig{BaseURL: server.URL, APIKeys: []string{"fixture-key"}, ServiceType: "claude"}
			var delays []time.Duration
			now := time.Unix(300, 0)
			pacer := newDiscoveryProbePacer(8)
			pacer.now = func() time.Time { return now }
			pacer.wait = func(_ context.Context, delay time.Duration) error {
				delays = append(delays, delay)
				now = now.Add(delay)
				return nil
			}

			models := []string{"fixture-model"}
			result := runDiscoveryProtocolProbe(t.Context(), channel, "messages", models, 5*time.Second, nil, pacer)
			assertDiscoveryProbePacingResult(t, result, test.wantSuccess, models)
			if got := attempts.Load(); got != int32(len(test.statuses)) {
				t.Errorf("probe made %d HTTP requests; want %d", got, len(test.statuses))
			}
			if got := pacer.result(); got != test.want || !slices.Equal(delays, test.wantDelays) {
				t.Errorf("probe pacing = %+v with %v delays; want %+v with %v", got, delays, test.want, test.wantDelays)
			}
		})
	}
}

func discoveryProbePacingServer(t *testing.T, statuses []int, failure string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	attempts := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		index := int(attempts.Add(1) - 1)
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages" || index >= len(statuses) {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if status := statuses[index]; status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, failure)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(server.Close)
	return server, attempts
}

func assertDiscoveryProbePacingResult(t *testing.T, result DiscoveryProtocolResult, wantSuccess bool, models []string) {
	t.Helper()
	if result.Success != wantSuccess {
		t.Fatalf("probe success = %t; want %t: %+v", result.Success, wantSuccess, result)
	}
	if wantSuccess {
		if result.Error != "" || !slices.Equal(result.SuccessModels, models) {
			t.Errorf("successful probe returned %+v; want models %v", result, models)
		}
	} else if result.Error == "" || !slices.Equal(result.FailedModels, models) {
		t.Errorf("failed probe returned %+v; want diagnostic for %v", result, models)
	}
}

func TestDiscoveryProbePacerHonorsCancellationAndRateFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pacer := newDiscoveryProbePacer(0)
		if report := pacer.result(); report.InitialRPM != defaultChannelDiscoveryRPM || report.EffectiveRPM != defaultChannelDiscoveryRPM {
			t.Fatalf("default probe pacing = %+v", report)
		}
		if err := pacer.waitForNext(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		started := time.Now()
		if err := pacer.waitForNext(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != time.Second {
			t.Fatalf("scheduled probe wait returned %v after %s", err, time.Since(started))
		}
		pacer = newDiscoveryProbePacer(1)
		pacer.observeRateLimited()
		pacer.observeRateLimited()
		if report := pacer.result(); report.EffectiveRPM != 1 || report.RateLimitedCount != 2 {
			t.Fatalf("rate limit floor report = %+v", report)
		}
	})
}
