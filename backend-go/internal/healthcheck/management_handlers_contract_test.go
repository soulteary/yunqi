package healthcheck

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
)

func TestChannelHealthHandlerReturnsPolicyAndStableChannelRecord(t *testing.T) {
	store := newFakeKeyHealthStore()
	record := metrics.KeyHealthRecord{
		ChannelType: "chat", ChannelID: "stable-id", KeyMask: "fixture…key",
		CheckKind: CheckKindL1, LastStatus: StatusOK, LastCheckAt: time.Now(),
	}
	if err := store.UpsertKeyHealth(record); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{ChannelUID: record.ChannelID}}}
	manager := NewManager(func() config.Config { return cfg }, store, nil, nil, Options{})
	api := healthTestRouter(manager)

	res := callHealthTestRoute(api, http.MethodGet, "/api/chat/channels/0/health")
	var body ChannelHealthView
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || body.ChannelType != "chat" || body.ChannelID != record.ChannelID ||
		len(body.Records) != 1 || body.Records[0].KeyMask != record.KeyMask {
		t.Fatalf("health view = HTTP %d, %+v", res.Code, body)
	}
	expected := cfg.ResolveHealthCheckPolicy(&cfg.ChatUpstream[0])
	if body.Policy.IntervalMinutes != expected.Interval.Minutes() || body.Policy.TimeoutMs != expected.Timeout.Milliseconds() {
		t.Fatalf("health policy = %+v, want %+v", body.Policy, expected)
	}
}

type failedChannelHealthStore struct{ KeyHealthStore }

func (failedChannelHealthStore) GetKeyHealthForChannel(string, string) ([]metrics.KeyHealthRecord, error) {
	return nil, errors.New("health store unavailable")
}

func TestHealthHandlersValidateIndexAndReturnEmptyRecordsWhenStoreFails(t *testing.T) {
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{ChannelUID: "fixture"}}}
	manager := NewManager(func() config.Config { return cfg }, failedChannelHealthStore{newFakeKeyHealthStore()}, nil, nil, Options{})
	api := healthTestRouter(manager)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/chat/channels/invalid/health", http.StatusBadRequest},
		{http.MethodGet, "/api/chat/channels/-1/health", http.StatusNotFound},
		{http.MethodPost, "/api/chat/channels/invalid/health/check", http.StatusBadRequest},
		{http.MethodPost, "/api/chat/channels/1/health/check", http.StatusNotFound},
	} {
		res := callHealthTestRoute(api, tc.method, tc.path)
		if res.Code != tc.want {
			t.Errorf("%s %s = HTTP %d, want %d", tc.method, tc.path, res.Code, tc.want)
		}
	}
	res := callHealthTestRoute(api, http.MethodGet, "/api/chat/channels/0/health")
	var view ChannelHealthView
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || view.Records == nil || len(view.Records) != 0 {
		t.Fatalf("failed store returned HTTP %d, records=%#v", res.Code, view.Records)
	}
}

func TestHealthTriggerOnlyQueuesAvailableNonDuplicateTasks(t *testing.T) {
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{ChannelUID: "first"}, {ChannelUID: "second"}}}
	manager := NewManager(func() config.Config { return cfg }, newFakeKeyHealthStore(), nil, nil, Options{})
	// Keep the queue deterministic without starting workers.
	manager.running = true
	manager.tasks = make(chan checkTask, 1)
	api := healthTestRouter(manager)
	check := func(path string, expectQueued bool) {
		t.Helper()
		res := callHealthTestRoute(api, http.MethodPost, path)
		var body struct {
			Queued bool `json:"queued"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusAccepted || body.Queued != expectQueued {
			t.Fatalf("trigger %s = HTTP %d, queued %t, want %t", path, res.Code, body.Queued, expectQueued)
		}
	}
	const first = "/api/chat/channels/0/health/check"
	const second = "/api/chat/channels/1/health/check"
	check(first, true)
	check(first, false)
	check(second, false)
	if task := <-manager.tasks; task.channelType != "chat" || task.channelIndex != 0 {
		t.Fatalf("first queued task = %+v", task)
	}
	check(second, true)
	if task := <-manager.tasks; task.channelType != "chat" || task.channelIndex != 1 {
		t.Fatalf("retried task = %+v", task)
	}
}

func healthTestRouter(manager *Manager) http.Handler {
	app := httpbridge.NewApp()
	app.Get("/api/chat/channels/:id/health", manager.ChannelHealthHandler("chat"))
	app.Post("/api/chat/channels/:id/health/check", manager.TriggerChannelCheckHandler("chat"))
	return httpbridge.Handler(app)
}

func callHealthTestRoute(api http.Handler, method, path string) *httptest.ResponseRecorder {
	resp := httptest.NewRecorder()
	api.ServeHTTP(resp, httptest.NewRequest(method, path, nil))
	return resp
}
