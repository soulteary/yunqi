package balanceprobe

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/quota"
	"github.com/soulteary/yunqi/internal/upstreamprobe"
	"github.com/stretchr/testify/require"
)

type balanceScanContractStore struct {
	*fakeStore
	scans atomic.Int32
	err   error
}

func (s *balanceScanContractStore) GetAllKeyHealth() ([]metrics.KeyHealthRecord, error) {
	s.scans.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return s.fakeStore.GetAllKeyHealth()
}

func TestBalanceProbeStartsOnceAndStopsPeriodicScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &balanceScanContractStore{fakeStore: newFakeStore()}
		m := NewManager(func() config.Config {
			return config.Config{BalanceCheck: &config.GlobalBalanceCheckConfig{MaxConcurrency: 1}}
		}, store, nil, Options{ScanInterval: time.Minute, StopTimeout: time.Second})
		m.Start()
		m.Start()
		active := m.lifetimeContext()
		synctest.Wait()
		require.EqualValues(t, 1, store.scans.Load())
		time.Sleep(time.Minute)
		synctest.Wait()
		require.EqualValues(t, 2, store.scans.Load())
		m.Stop()
		m.Stop()
		require.ErrorIs(t, active.Err(), context.Canceled)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.EqualValues(t, 2, store.scans.Load())
	})
}

func TestBalanceProbeScanErrorRechecksEligibleChannelsOnly(t *testing.T) {
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	enabled, disabled := true, false
	cfg := config.Config{
		BalanceCheck: &config.GlobalBalanceCheckConfig{Enabled: &enabled},
		ImagesUpstream: []config.UpstreamConfig{
			{ChannelUID: "fixture-inactive", Status: "disabled", APIKeys: []string{"fixture-inactive-key"}},
			{ChannelUID: "fixture-no-key", APIKeys: []string{" ", "fixture-disabled-key"}, APIKeyConfigs: []config.APIKeyConfig{{Key: "fixture-disabled-key", Enabled: &disabled}}},
			{APIKeys: []string{" ", " fixture-active-key ", "fixture-disabled-key", "fixture-cooldown-key"},
				APIKeyConfigs: []config.APIKeyConfig{{Key: "fixture-disabled-key", Enabled: &disabled}},
				DisabledAPIKeys: []config.DisabledKeyInfo{
					{Key: "fixture-cooldown-key", DisabledAt: now.Format(time.RFC3339), RecoverAt: now.Add(time.Hour).Format(time.RFC3339)},
				},
			},
		},
	}
	store := &balanceScanContractStore{fakeStore: newFakeStore(), err: errors.New("fixture temporary read failure")}
	m := NewManager(func() config.Config { return cfg }, store, nil, Options{Now: func() time.Time { return now }})
	m.running = true
	m.scan()
	require.Len(t, m.tasks, 1)
	require.Equal(t, checkTask{channelType: "images", channelIndex: 2}, <-m.tasks)
	upstream := &cfg.ImagesUpstream[2]
	require.Equal(t, "2", stableChannelID(upstream, 2))
	require.Equal(t, 1, eligibleBalanceKeys(upstream, now))
	require.Equal(t, []string{"fixture-active-key"}, eligibleBalanceKeyList(upstream, now))
	require.False(t, m.TriggerChannelBalanceCheck("fixture-unknown", 0))
	require.False(t, m.TriggerChannelBalanceCheck("images", -1))
}

func TestBalanceProbeFullQueueLeavesRejectedChannelEligibleForRetry(t *testing.T) {
	cfg := config.Config{VectorsUpstream: []config.UpstreamConfig{{}, {}}}
	m := newTestManager(cfg, newFakeStore(), &fakeQuota{})
	m.running = true
	m.tasks = make(chan checkTask, 1)
	require.True(t, m.TriggerChannelBalanceCheck("vectors", 0))
	require.False(t, m.TriggerChannelBalanceCheck("vectors", 1))
	require.Equal(t, checkTask{channelType: "vectors", channelIndex: 0}, <-m.tasks)
	require.True(t, m.TriggerChannelBalanceCheck("vectors", 1))
	require.Equal(t, checkTask{channelType: "vectors", channelIndex: 1}, <-m.tasks)
}

func TestBalanceProbeAggregatesCurrencyAndCreditsAndBoundsReportedErrors(t *testing.T) {
	var totals balanceAggregate
	totals.add(upstreamprobe.BalanceProbeResult{
		Provider: "fixture-credit", Identified: true, OriginalUnit: "credits",
		Remaining: floatPtr(50), Used: floatPtr(50), Limit: floatPtr(100),
	}, 50)
	totals.add(upstreamprobe.BalanceProbeResult{
		Provider: "fixture-currency", Identified: true, OriginalUnit: "USD",
		Remaining: floatPtr(2), Used: floatPtr(1), Limit: floatPtr(3),
	}, 50)
	totals.add(upstreamprobe.BalanceProbeResult{Identified: true}, 50)
	totals.add(upstreamprobe.BalanceProbeResult{Identified: true, Unlimited: true}, 50)
	totals.add(upstreamprobe.BalanceProbeResult{Err: errors.New("fixture timeout")}, 50)
	values := totals.values()
	require.Len(t, values, 2)
	require.Equal(t, quota.DimCurrency, values[0].Dimension)
	require.Equal(t, floatPtr(3), values[0].Remaining)
	require.Equal(t, floatPtr(5), values[0].Limit)
	require.Equal(t, quota.DimCredits, values[1].Dimension)
	require.Equal(t, floatPtr(50), values[1].Remaining)

	store := newFakeStore()
	m := newTestManager(config.Config{}, store, &fakeQuota{})
	const uid, mask = "fixture-channel", "fixture***key"
	diagnostic := strings.Repeat("x", 250)
	m.recordKeyResult("chat", uid, mask, metrics.KeyHealthRecord{ConsecutiveFailures: 2}, upstreamprobe.BalanceProbeResult{Err: errors.New(diagnostic)}, 50, time.Now())
	records, err := store.GetKeyHealthForChannel("chat", uid)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.EqualValues(t, 3, records[0].ConsecutiveFailures)
	var detail keyBalanceDetail
	require.NoError(t, json.Unmarshal([]byte(records[0].Detail), &detail))
	require.Equal(t, diagnostic[:200]+"...", detail.Error)
}
