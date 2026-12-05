package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestImagesAndGeminiHistoryRetainRecentUsageAtProtocolRoutes(t *testing.T) {
	manager, sch := newChannelTelemetryFixture(t, nil)
	images, gemini := sch.GetImagesMetricsManager(), sch.GetGeminiMetricsManager()
	images.RecordSuccess(telemetryImagesBase, telemetryActiveKey, "openai", "image-fixture")
	images.RecordSuccess(telemetryImagesBase, telemetryPastKey, "openai", "image-fixture")
	gemini.RecordSuccess("https://gemini.example.test", telemetryActiveKey, "gemini", "gemini-fixture")
	app := httpbridge.NewApp()
	app.Get("/images/history", GetImagesChannelMetricsHistory(images, manager))
	app.Get("/images/:id/history/keys", GetImagesChannelKeyMetricsHistory(images, manager))
	app.Get("/gemini/:id/history/keys", GetGeminiChannelKeyMetricsHistory(gemini, manager))
	handler := httpbridge.Handler(app)

	var channelHistory []MetricsHistoryResponse
	require.NoError(t, json.Unmarshal(telemetryResponse(t, handler, http.MethodGet, "/images/history?duration=6h", http.StatusOK), &channelHistory))
	require.Len(t, channelHistory, 1)
	require.EqualValues(t, 2, channelHistory[0].Summary.TotalRequests)
	for _, test := range []struct {
		path         string
		wantRequests int64
	}{
		{"/images/0/history/keys?duration=6h", 2},
		{"/gemini/0/history/keys?duration=6h", 1},
	} {
		var keyHistory ChannelKeyMetricsHistoryResponse
		body := telemetryResponse(t, handler, http.MethodGet, test.path, http.StatusOK)
		require.NoError(t, json.Unmarshal(body, &keyHistory))
		require.EqualValues(t, test.wantRequests, keyHistory.Summary.TotalRequests)
		require.NotEmpty(t, keyHistory.Keys)
		require.NotContains(t, string(body), telemetryActiveKey)
	}
	require.Contains(t, string(telemetryResponse(t, handler, http.MethodGet, "/gemini/0/history/keys?duration=not-a-duration", http.StatusBadRequest)), "Invalid duration")
}

func TestChannelHistoryKeepsHealthyBucketsWhenAnotherKeyQueryFails(t *testing.T) {
	const base = "https://history.example.test"
	start := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	good := metrics.GenerateMetricsIdentityKey(base, "available", "openai")
	bad := metrics.GenerateMetricsIdentityKey(base, "unavailable", "openai")
	store := &partialChannelHistoryStore{goodKey: good, badKey: bad, at: start}
	buckets := filterBucketsByURLs(store, "Images", start, 3600, []string{base, base + "/"}, []string{"unavailable", "available"}, "openai")
	bucket := findBucketWithRequests(buckets)
	require.NotNil(t, bucket)
	require.EqualValues(t, 3, bucket.TotalRequests)
	require.Equal(t, start, bucket.Timestamp)
	models := filterModelBucketsByURLs(store, "Images", start, 3600, []string{base, base + "/"}, []string{"unavailable", "available"}, "openai")
	require.Len(t, models, 1)
	require.Equal(t, "fixture-model", models[0].Model)
	require.EqualValues(t, 3, models[0].TotalRequests)
}

func TestChannelHistoryNormalizesCustomDurationAndSortsFallbackBuckets(t *testing.T) {
	first := time.Unix(5400, 0)
	second := first.Add(time.Hour)
	buckets := fillEmptyBuckets(map[int64]*metrics.AggregatedBucket{
		second.Unix(): {Timestamp: second, TotalRequests: 5},
		first.Unix():  {Timestamp: first, TotalRequests: 2},
	}, first, second, 0)
	require.Len(t, buckets, 2)
	require.Equal(t, first, buckets[0].Timestamp)
	require.Equal(t, second, buckets[1].Timestamp)
	require.EqualValues(t, 2, buckets[0].TotalRequests)
	require.EqualValues(t, 5, buckets[1].TotalRequests)

	ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodGet, "/history?duration=999d", nil))
	duration, interval := parseHistoryDuration(ctx)
	keyDuration, keyInterval := parseKeyHistoryDuration(ctx)
	require.Equal(t, 366*24*time.Hour, duration)
	require.Equal(t, duration, keyDuration)
	require.Equal(t, 48*time.Hour, interval)
	require.Equal(t, interval, keyInterval)
	today, err := parseExtendedDuration("today")
	require.NoError(t, err)
	require.GreaterOrEqual(t, today, time.Minute)
	require.LessOrEqual(t, today, 25*time.Hour)
}

func TestResponsesPromotionUpdatesTheSavedResponsesChannel(t *testing.T) {
	manager, _ := newChannelTelemetryFixture(t, nil)
	app := httpbridge.NewApp()
	app.Post("/responses/:id/promotion", SetResponsesChannelPromotion(manager))
	handler := httpbridge.Handler(app)
	setPromotion := func(raw string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/responses/0/promotion", strings.NewReader(raw))
		request.Header.Set("Content-Type", "application/json")
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, request)
		return writer
	}
	before := time.Now()
	response := setPromotion(`{"duration":120}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	until := manager.GetConfig().ResponsesUpstream[0].PromotionUntil
	require.NotNil(t, until)
	require.True(t, until.After(before.Add(time.Minute)))
	require.Nil(t, manager.GetConfig().ImagesUpstream[0].PromotionUntil)
	cleared := setPromotion(`{"duration":0}`)
	require.Equal(t, http.StatusOK, cleared.Code)
	require.Nil(t, manager.GetConfig().ResponsesUpstream[0].PromotionUntil)
}

func TestChannelImportReportsInvalidUpstreamUsingLocalFallbackNames(t *testing.T) {
	manager, _ := newChannelTelemetryFixture(t, nil)
	app := httpbridge.NewApp()
	app.Post("/import/confirm", ImportChannelsConfirm(manager))
	const input = `{"pack":{"channels":[{"channelType":"images","channel":{"name":"  operator title  ","serviceType":"gemini"}},{"channelType":"images","channel":{"serviceType":"gemini"}}]}}`
	request := httptest.NewRequest(http.MethodPost, "/import/confirm", strings.NewReader(input))
	request.Header.Set("Content-Type", "application/json")
	writer := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(writer, request)
	require.Equal(t, http.StatusOK, writer.Code)
	var report struct{ Imported, Errors []string }
	require.NoError(t, json.Unmarshal(writer.Body.Bytes(), &report))
	require.Empty(t, report.Imported)
	require.Len(t, report.Errors, 2)
	require.Contains(t, report.Errors[0], "(operator title)")
	require.Contains(t, report.Errors[1], "(imported)")
	require.Len(t, manager.GetConfig().ImagesUpstream, 1)
}

type partialChannelHistoryStore struct {
	fakePersistenceStore
	goodKey, badKey string
	at              time.Time
}

func (store *partialChannelHistoryStore) QueryAggregatedHistory(_ string, _ time.Time, _ int64, key, _ string) ([]metrics.AggregatedBucket, error) {
	switch key {
	case store.badKey:
		return nil, errors.New("fixture cannot read one key's history")
	case store.goodKey:
		return []metrics.AggregatedBucket{{Timestamp: store.at, TotalRequests: 3}}, nil
	default:
		return nil, nil
	}
}

func (store *partialChannelHistoryStore) QueryModelAggregatedHistory(_ string, _ time.Time, _ int64, key, _ string) ([]metrics.ModelAggregatedBucket, error) {
	rows, err := store.QueryAggregatedHistory("", time.Time{}, 0, key, "")
	if len(rows) == 0 {
		return nil, err
	}
	return []metrics.ModelAggregatedBucket{{Model: "fixture-model", Timestamp: rows[0].Timestamp, TotalRequests: rows[0].TotalRequests}}, nil
}
