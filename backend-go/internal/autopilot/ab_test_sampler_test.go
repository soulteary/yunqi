package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

// ── shadowRequestBudget 测试 ──

func TestShadowRequestBudget_TryConsume(t *testing.T) {
	b := newShadowRequestBudget(3)
	b.timeFunc = func() time.Time { return time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC) }

	if !b.TryConsume() {
		t.Fatal("first consume should succeed")
	}
	if !b.TryConsume() {
		t.Fatal("second consume should succeed")
	}
	if !b.TryConsume() {
		t.Fatal("third consume should succeed")
	}
	if b.TryConsume() {
		t.Fatal("fourth consume should fail (budget exhausted)")
	}
	if b.Remaining() != 0 {
		t.Fatalf("remaining should be 0, got %d", b.Remaining())
	}
	if b.Used() != 3 {
		t.Fatalf("used should be 3, got %d", b.Used())
	}
}

func TestShadowRequestBudget_HourlyReset(t *testing.T) {
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	b := newShadowRequestBudget(2)
	b.timeFunc = func() time.Time { return now }

	b.TryConsume()
	b.TryConsume()
	if b.TryConsume() {
		t.Fatal("budget should be exhausted at hour 12")
	}

	// 推进 1 小时，预算应重置
	nextHour := now.Add(time.Hour)
	b.timeFunc = func() time.Time { return nextHour }
	if !b.TryConsume() {
		t.Fatal("budget should reset after hour change")
	}
}

func TestShadowRequestBudget_DefaultLimit(t *testing.T) {
	b := newShadowRequestBudget(0)
	if b.hourlyLimit != int32(DefaultABTestMaxShadowPerHour) {
		t.Fatalf("default limit should be %d, got %d", DefaultABTestMaxShadowPerHour, b.hourlyLimit)
	}
}

// ── ShadowCandidateCache 测试 ──

func TestShadowCandidateCache_StoreGet(t *testing.T) {
	c := NewShadowCandidateCache()

	candidates := []RoutingCandidate{
		{ChannelUID: "ch1", TotalScore: 10},
		{ChannelUID: "ch2", TotalScore: 8},
	}
	c.Store("claude-3", "messages", candidates)

	result := c.Get("claude-3", "messages")
	if len(result) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(result))
	}
	if result[0].ChannelUID != "ch1" {
		t.Fatalf("expected ch1, got %s", result[0].ChannelUID)
	}
}

func TestShadowCandidateCache_GetMiss(t *testing.T) {
	c := NewShadowCandidateCache()
	result := c.Get("nonexistent", "messages")
	if result != nil {
		t.Fatalf("expected nil, got %v", result)
	}
}

func TestShadowCandidateCache_ReturnsCopy(t *testing.T) {
	c := NewShadowCandidateCache()
	candidates := []RoutingCandidate{
		{ChannelUID: "ch1", TotalScore: 10},
	}
	c.Store("m", "k", candidates)

	result := c.Get("m", "k")
	result[0].ChannelUID = "modified"

	original := c.Get("m", "k")
	if original[0].ChannelUID == "modified" {
		t.Fatal("Get should return a copy, not modify the original")
	}
}

func TestSelectShadowCandidatesSkipsHardConstraintFailures(t *testing.T) {
	candidates := []RoutingCandidate{
		{ChannelUID: "filtered-top", Selected: false},
		{ChannelUID: "primary", Selected: true},
		{ChannelUID: "eligible-1", Selected: true},
		{ChannelUID: "eligible-2", Selected: true},
	}

	selected := selectShadowCandidates(candidates, "primary", 2)
	if len(selected) != 2 || selected[0].ChannelUID != "eligible-1" || selected[1].ChannelUID != "eligible-2" {
		t.Fatalf("selected shadow candidates = %v", selected)
	}
	if got := selectShadowCandidates(candidates[:1], "primary", 1); len(got) != 0 {
		t.Fatalf("all filtered candidates should disable shadow request: %v", got)
	}
}

// ── ABTestSampler 测试 ──

func newTestABTestSampler(t *testing.T, enabled bool, sampleRatio float64) (*ABTestSampler, *ABTestStore) {
	t.Helper()
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}
	sampler := NewABTestSampler(store, func() ABTestSamplerConfig {
		return ABTestSamplerConfig{
			Enabled:                  enabled,
			SampleRatio:              sampleRatio,
			MaxShadowRequestsPerHour: 100,
			ShadowCandidateCount:     1,
		}
	})
	return sampler, store
}

func TestABTestSampler_ShouldSample_Disabled(t *testing.T) {
	sampler, _ := newTestABTestSampler(t, false, 1.0)
	if sampler.ShouldSample(false) {
		t.Fatal("ShouldSample should return false when disabled")
	}
}

func TestABTestSampler_ShouldSample_KillSwitch(t *testing.T) {
	sampler, _ := newTestABTestSampler(t, true, 1.0)
	if sampler.ShouldSample(true) {
		t.Fatal("ShouldSample should return false when KillSwitch is active")
	}
}

func TestABTestSampler_ShouldSample_ZeroRatio(t *testing.T) {
	sampler, _ := newTestABTestSampler(t, true, 0)
	if sampler.ShouldSample(false) {
		t.Fatal("ShouldSample should return false when SampleRatio is 0")
	}
}

func TestABTestSampler_ShouldSample_BudgetExhausted(t *testing.T) {
	sampler, _ := newTestABTestSampler(t, true, 1.0)
	// 耗尽预算
	for i := 0; i < 100; i++ {
		sampler.budget.TryConsume()
	}
	if sampler.ShouldSample(false) {
		t.Fatal("ShouldSample should return false when budget is exhausted")
	}
}

func TestABTestSampler_ShouldSample_ProbabilitySampling(t *testing.T) {
	// SampleRatio=1.0 表示所有请求都应被采样
	sampler, _ := newTestABTestSampler(t, true, 1.0)
	// 在 SampleRatio=1.0 时，randomFloat() < 1.0 总是 true（randomFloat 返回 [0,1)）
	// 但由于 randomFloat 使用 crypto/rand，理论上不可能返回精确的 1.0
	// 所以我们只检查：多次采样中至少有一次命中
	// 注意：理论上 randomFloat() 可能返回 0，但 < 1.0 仍然为 true
	hit := false
	for i := 0; i < 10; i++ {
		if sampler.ShouldSample(false) {
			hit = true
			break
		}
	}
	if !hit {
		t.Fatal("ShouldSample with ratio=1.0 should almost always return true")
	}
}

// ── A/B 测试：主请求路径不变不变量验证 ──

func TestABTestSampler_PrimaryPathUnaffected(t *testing.T) {
	// 验证：即使 A/B 测试启用，主请求路径的延迟不受影子请求影响。
	// 核心不变量：ExecuteShadowRequest 是异步的（goroutine），立即返回。
	sampler, _ := newTestABTestSampler(t, true, 1.0)

	// 记录是否触发了影子请求（不应该发生，因为缓存为空）
	shadowDispatched := make(chan struct{}, 1)

	// 使用一个 mock HTTP server 作为影子目标（不应被调用）
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shadowDispatched <- struct{}{}
		w.WriteHeader(200)
	}))
	defer mockServer.Close()

	start := time.Now()
	// ExecuteShadowRequest 应立即返回（候选缓存为空，不会发起实际请求）
	sampler.ExecuteShadowRequest(
		context.Background(),
		&config.ConfigManager{},
		[]byte(`{"model":"test"}`),
		"test-model",
		"messages",
		"primary-channel",
		200,
		100,
	)
	elapsed := time.Since(start)

	// 主路径关键指标：ExecuteShadowRequest 应在 5ms 内返回
	// （仅做配置检查 + 缓存查找，不执行 HTTP）
	if elapsed > 5*time.Millisecond {
		t.Fatalf("ExecuteShadowRequest should return in <5ms, took %v (possible blocking on primary path)", elapsed)
	}

	// 影子请求不应被发送（缓存为空）
	select {
	case <-shadowDispatched:
		t.Fatal("shadow request should not be dispatched when candidate cache is empty")
	case <-time.After(100 * time.Millisecond):
		// 预期：影子请求未被触发
	}
}

func TestABTestSampler_ExecuteShadowPersistsResultAfterPrimaryReturns(t *testing.T) {
	type shadowRequest struct {
		method, path, authorization, model string
		decodeError                        error
	}
	requests := make(chan shadowRequest, 1)
	respond := make(chan struct{})
	release := sync.OnceFunc(func() { close(respond) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		err := json.NewDecoder(r.Body).Decode(&payload)
		requests <- shadowRequest{r.Method, r.URL.Path, r.Header.Get("Authorization"), payload.Model, err}
		select {
		case <-respond:
			w.WriteHeader(http.StatusAccepted)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(release)

	manager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{{
			ChannelUID:  "shadow",
			Name:        "shadow",
			ServiceType: "openai",
			BaseURL:     upstream.URL,
			APIKeys:     []string{"shadow-key"},
		}},
	})
	t.Cleanup(cleanup)
	sampler, store := newTestABTestSampler(t, true, 1)
	sampler.client = upstream.Client()
	sampler.OnCandidatesRanked()("test-model", "messages", []RoutingCandidate{
		{ChannelUID: "filtered", ChannelKind: "messages"},
		{ChannelUID: "primary", ChannelKind: "messages", Selected: true},
		{ChannelUID: "shadow", ChannelKind: "messages", Selected: true},
	})
	require.Len(t, sampler.CandidateCache().Get("test-model", "messages"), 3)

	primary, cancel := context.WithCancel(t.Context())
	cancel()
	returned := make(chan struct{})
	go func() {
		sampler.ExecuteShadowRequest(primary, manager, []byte(`{"model":"test-model","max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`),
			"test-model", "messages", "primary", http.StatusCreated, 44)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("shadow request blocked the primary path")
	}
	select {
	case request := <-requests:
		require.NoError(t, request.decodeError)
		require.Equal(t, http.MethodPost, request.method)
		require.Equal(t, "/v1/chat/completions", request.path)
		require.Equal(t, "Bearer shadow-key", request.authorization)
		require.Equal(t, "test-model", request.model)
	case <-time.After(5 * time.Second):
		t.Fatal("shadow request did not reach the configured upstream")
	}
	require.Empty(t, store.ListRecent(1))
	release()

	require.Eventually(t, func() bool {
		var count int
		return store.db.QueryRow(`SELECT COUNT(*) FROM ab_test_records`).Scan(&count) == nil && count == 1
	}, 5*time.Second, 10*time.Millisecond)
	reloaded, err := NewABTestStoreWithDB(store.db)
	require.NoError(t, err)
	records := reloaded.ListRecent(1)
	require.Len(t, records, 1)
	record := records[0]
	require.NotEmpty(t, record.RecordUID)
	require.Equal(t, "test-model", record.Model)
	require.Equal(t, "messages", record.ChannelKind)
	require.Equal(t, "primary", record.PrimaryChannelUID)
	require.Equal(t, http.StatusCreated, record.PrimaryStatusCode)
	require.EqualValues(t, 44, record.PrimaryLatencyMs)
	require.True(t, record.PrimarySuccess)
	require.Equal(t, "shadow", record.ShadowChannelUID)
	require.Equal(t, http.StatusAccepted, record.ShadowStatusCode)
	require.True(t, record.ShadowSuccess)
	require.Empty(t, record.ShadowError)
	require.False(t, record.CreatedAt.IsZero())
}

func TestABTestSampler_ShadowTransportFailurePreservesPrimaryResult(t *testing.T) {
	sampler, _ := newTestABTestSampler(t, true, 1)
	sampler.client.Transport = modelImportRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, errors.New("shadow transport unavailable")
	})
	upstream := &config.UpstreamConfig{
		ServiceType: "openai",
		BaseURL:     "https://shadow.invalid",
		APIKeys:     []string{"shadow-key"},
	}
	shadow := RoutingCandidate{ChannelUID: "shadow", ChannelKind: "messages"}
	record := sampler.executeShadowHTTPRequest(t.Context(), &config.ConfigManager{}, upstream, shadow,
		[]byte(`{"model":"test-model"}`), "test-model", "messages", "primary", http.StatusOK, 33)
	require.NotNil(t, record)
	require.True(t, record.PrimarySuccess)
	require.EqualValues(t, 33, record.PrimaryLatencyMs)
	require.Equal(t, "shadow", record.ShadowChannelUID)
	require.False(t, record.ShadowSuccess)
	require.Zero(t, record.ShadowStatusCode)
	require.Contains(t, record.ShadowError, "shadow transport unavailable")
}

// ── ABTestStore 测试 ──

func TestABTestStore_RecordAndGetStats(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}

	// 写入几条记录
	store.Record(&ABTestRecord{
		RecordUID:         "r1",
		Model:             "test-model",
		ChannelKind:       "messages",
		PrimaryChannelUID: "primary",
		PrimarySuccess:    true,
		ShadowChannelUID:  "shadow",
		ShadowSuccess:     true,
		ShadowLatencyMs:   200,
		ShadowCostUSD:     0.001,
	})
	store.Record(&ABTestRecord{
		RecordUID:         "r2",
		Model:             "test-model",
		ChannelKind:       "messages",
		PrimaryChannelUID: "primary",
		PrimarySuccess:    true,
		ShadowChannelUID:  "shadow",
		ShadowSuccess:     false,
		ShadowLatencyMs:   500,
		ShadowCostUSD:     0.002,
	})

	stats := store.GetStats()
	if stats.TotalRecords != 2 {
		t.Fatalf("expected 2 records, got %d", stats.TotalRecords)
	}
	if stats.ShadowSuccessCnt != 1 {
		t.Fatalf("expected 1 shadow success, got %d", stats.ShadowSuccessCnt)
	}
	if stats.ShadowFailCnt != 1 {
		t.Fatalf("expected 1 shadow fail, got %d", stats.ShadowFailCnt)
	}
	if stats.ShadowSuccessRate != 0.5 {
		t.Fatalf("expected 0.5 success rate, got %f", stats.ShadowSuccessRate)
	}
	if stats.TotalShadowCostUSD != 0.003 {
		t.Fatalf("expected $0.003 total cost, got %f", stats.TotalShadowCostUSD)
	}
}

func TestABTestStore_ListRecent(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}

	for i := 0; i < 5; i++ {
		store.Record(&ABTestRecord{
			RecordUID:   fmt.Sprintf("r%d", i),
			Model:       "test-model",
			ChannelKind: "messages",
		})
	}

	recent := store.ListRecent(3)
	if len(recent) != 3 {
		t.Fatalf("expected 3 recent records, got %d", len(recent))
	}
	// 最新的在前
	if recent[0].RecordUID != "r4" {
		t.Fatalf("expected r4 (newest), got %s", recent[0].RecordUID)
	}
}

func TestABTestStore_ByChannelStats(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}

	store.Record(&ABTestRecord{
		RecordUID:        "r1",
		ShadowChannelUID: "ch-a",
		ShadowSuccess:    true,
		ShadowLatencyMs:  100,
		ShadowCostUSD:    0.001,
	})
	store.Record(&ABTestRecord{
		RecordUID:        "r2",
		ShadowChannelUID: "ch-a",
		ShadowSuccess:    false,
		ShadowLatencyMs:  300,
		ShadowCostUSD:    0.002,
	})
	store.Record(&ABTestRecord{
		RecordUID:        "r3",
		ShadowChannelUID: "ch-b",
		ShadowSuccess:    true,
		ShadowLatencyMs:  200,
		ShadowCostUSD:    0.001,
	})

	stats := store.GetStats()
	chA := stats.ByChannel["ch-a"]
	if chA == nil {
		t.Fatal("expected ch-a stats")
	}
	if chA.Count != 2 {
		t.Fatalf("expected 2 for ch-a, got %d", chA.Count)
	}
	if chA.SuccessRate != 0.5 {
		t.Fatalf("expected 0.5 success rate for ch-a, got %f", chA.SuccessRate)
	}

	chB := stats.ByChannel["ch-b"]
	if chB == nil {
		t.Fatal("expected ch-b stats")
	}
	if chB.SuccessRate != 1.0 {
		t.Fatalf("expected 1.0 success rate for ch-b, got %f", chB.SuccessRate)
	}
}

// ── Handler 测试 ──

func TestABTestResultsHandler_DisabledByDefault(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}
	sampler := NewABTestSampler(store, func() ABTestSamplerConfig {
		return ABTestSamplerConfig{Enabled: false}
	})

	deps := &ABTestDeps{
		Sampler: sampler,
		Store:   store,
	}

	w := httptest.NewRecorder()
	c, router := httpbridge.TestContext(w)
	router.Get("/api/autopilot/ab-test-results", handleABTestResults(deps))
	fiberRequest, _ := http.NewRequest("GET", "/api/autopilot/ab-test-results", nil)
	httpbridge.SetRequest(c, fiberRequest)
	httpbridge.Handler(router).ServeHTTP(w, httpbridge.Request(c))

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestABTestEmergencyStopHandler(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	if err != nil {
		t.Fatalf("NewABTestStoreWithDB: %v", err)
	}
	sampler := NewABTestSampler(store, func() ABTestSamplerConfig {
		return ABTestSamplerConfig{Enabled: true}
	})

	deps := &ABTestDeps{
		Sampler: sampler,
		Store:   store,
	}

	w := httptest.NewRecorder()
	c, router := httpbridge.TestContext(w)
	router.Post("/api/autopilot/ab-test/emergency-stop", handleABTestEmergencyStop(deps))
	fiberRequest, _ := http.NewRequest("POST", "/api/autopilot/ab-test/emergency-stop", nil)
	httpbridge.SetRequest(c, fiberRequest)
	httpbridge.Handler(router).ServeHTTP(w, httpbridge.Request(c))

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}
