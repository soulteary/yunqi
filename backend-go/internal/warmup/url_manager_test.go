package warmup

import (
	"slices"
	"testing"
	"time"
)

func TestURLManagerOrdersHealthyRetryableAndCoolingEndpoints(t *testing.T) {
	const channel = 3
	urls := []string{"https://first.example.test", "https://second.example.test", "https://third.example.test"}
	manager := NewURLManager(time.Minute, 3)
	requireOrder(t, manager, channel, urls, []int{0, 1, 2}, []bool{true, true, true})

	manager.MarkFailure(channel, urls[0])
	manager.MarkFailure(channel, urls[0])
	manager.MarkFailure(channel, urls[1])
	now := time.Now()
	for _, endpoint := range manager.channelStates[channel].URLs {
		switch endpoint.OriginalIdx {
		case 0:
			endpoint.LastFailTime = now.Add(-2 * time.Minute)
		case 1:
			endpoint.LastFailTime = now.Add(-30 * time.Second)
		}
	}
	requireOrder(t, manager, channel, urls, []int{2, 0, 1}, []bool{true, true, false})

	manager.MarkSuccess(channel, urls[1])
	requireOrder(t, manager, channel, urls, []int{1, 2, 0}, []bool{true, true, true})

	stats := manager.GetStats()["channels"].(map[int]interface{})
	endpointStats := stats[channel].(map[string]interface{})["urls"].([]map[string]interface{})
	if recovered := endpointStats[0]; recovered["total_requests"] != int64(2) ||
		recovered["total_failures"] != int64(1) || recovered["fail_count"] != 0 {
		t.Fatalf("recovered endpoint counters = %v", recovered)
	}
}

func TestURLManagerPrioritizesFewerFailuresThenOriginalIndex(t *testing.T) {
	const channel = 7
	urls := []string{"https://first.example.test", "https://second.example.test", "https://third.example.test"}
	manager := NewURLManager(time.Minute, 3)
	manager.GetSortedURLs(channel, urls)
	for _, url := range []string{urls[0], urls[1], urls[1], urls[2]} {
		manager.MarkFailure(channel, url)
	}
	now := time.Now()
	for _, endpoint := range manager.channelStates[channel].URLs {
		endpoint.LastFailTime = now.Add(-2 * time.Minute)
	}
	requireOrder(t, manager, channel, urls, []int{0, 2, 1}, []bool{true, true, true})

	for _, endpoint := range manager.channelStates[channel].URLs {
		endpoint.LastFailTime = now.Add(-time.Duration(3-endpoint.OriginalIdx) * time.Second)
	}
	requireOrder(t, manager, channel, urls, []int{0, 1, 2}, []bool{false, false, false})
}

func TestURLManagerRefreshesChangedConfigurationAndInvalidatesState(t *testing.T) {
	const firstChannel, secondChannel = 4, 8
	a, b, c := "https://a.example.test", "https://b.example.test", "https://c.example.test"
	manager := NewURLManager(0, 0)
	if stats := manager.GetStats(); stats["failure_cooldown"] != "30s" || stats["max_fail_count"] != 3 {
		t.Fatalf("default manager options = %v", stats)
	}

	manager.MarkSuccess(firstChannel, a)
	manager.MarkFailure(firstChannel, a)
	if got := manager.GetSortedURLs(firstChannel, nil); len(got) != 0 {
		t.Fatalf("empty channel returned %v", got)
	}
	requireOrder(t, manager, firstChannel, []string{a}, []int{0}, []bool{true})
	requireOrder(t, manager, firstChannel, []string{a, b}, []int{0, 1}, []bool{true, true})
	manager.MarkFailure(firstChannel, b)
	requireOrder(t, manager, firstChannel, []string{a, b}, []int{0, 1}, []bool{true, false})
	requireOrder(t, manager, firstChannel, []string{a, c}, []int{0, 1}, []bool{true, true})
	requireOrder(t, manager, firstChannel, []string{a, b, c}, []int{0, 1, 2}, []bool{true, true, true})

	requireOrder(t, manager, secondChannel, []string{a, b}, []int{0, 1}, []bool{true, true})
	manager.InvalidateChannel(firstChannel)
	if count := manager.GetStats()["total_channels"]; count != 1 {
		t.Fatalf("one-channel reset left %v channels, want 1", count)
	}
	if stats := manager.GetStats()["channels"].(map[int]interface{}); stats[secondChannel] == nil {
		t.Fatal("one-channel reset removed the other channel")
	}
	manager.InvalidateAll()
	if count := manager.GetStats()["total_channels"]; count != 0 {
		t.Fatalf("full reset left %v channels", count)
	}
}

func requireOrder(t *testing.T, manager *URLManager, channel int, urls []string, indexes []int, success []bool) {
	t.Helper()
	got := manager.GetSortedURLs(channel, urls)
	want := make([]URLLatencyResult, len(indexes))
	for i, index := range indexes {
		want[i] = URLLatencyResult{URL: urls[index], OriginalIdx: index, Success: success[i]}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("endpoint order = %+v, want %+v", got, want)
	}
}
