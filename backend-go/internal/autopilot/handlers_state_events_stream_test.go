package autopilot

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/redaction"
)

const stateEventStreamTestPath = "/health-center/state-events/stream"

func TestStateEventStreamRejectsRequestsWithoutBusOrUpgrade(t *testing.T) {
	cases := []struct {
		name   string
		bus    *eventbus.Bus
		status int
	}{
		{"bus unavailable", nil, http.StatusServiceUnavailable},
		{"ordinary HTTP request", eventbus.NewBus(), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := httpbridge.NewApp()
			RegisterRoutes(router, &Manager{eventBus: tc.bus})
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, stateEventStreamTestPath, nil)
			httpbridge.Handler(router).ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Errorf("state event stream status = %d, want %d", response.Code, tc.status)
			}
		})
	}
}

func TestStateEventStreamRedactsPayloadsAndUnsubscribes(t *testing.T) {
	bus := eventbus.NewBus()
	socket := dialStateEventStream(t, bus)
	if got := socket.Subprotocol(); got != "state-events-test" {
		t.Errorf("negotiated protocol = %q, want state-events-test", got)
	}
	waitForStateEventSubscribers(t, bus, 1)
	bus.Publish(eventbus.Event{
		Type:    eventbus.TypeCircuitBreakerStateChanged,
		Scope:   eventbus.ScopeMetrics,
		Subject: "channel-example",
		From:    "closed",
		To:      "open",
		Payload: map[string]any{"apiKey": "test-credential-value", "retryAfter": "1s"},
	})
	var got eventbus.Event
	if err := socket.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	if got.UID == "" || got.Type != eventbus.TypeCircuitBreakerStateChanged || got.Scope != eventbus.ScopeMetrics ||
		got.Subject != "channel-example" || got.From != "closed" || got.To != "open" {
		t.Errorf("forwarded state event = %+v", got)
	}
	if got.Payload["apiKey"] != redaction.Mask || got.Payload["retryAfter"] != "1s" {
		t.Errorf("forwarded state event payload = %+v", got.Payload)
	}
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
	waitForStateEventSubscribers(t, bus, 0)
}

func TestStateEventStreamUnsubscribesWhenAnEventCannotBeEncoded(t *testing.T) {
	bus := eventbus.NewBus()
	socket := dialStateEventStream(t, bus)
	waitForStateEventSubscribers(t, bus, 1)
	bus.Publish(eventbus.Event{
		Type:    eventbus.TypeCapabilityDrift,
		Payload: map[string]any{"unsupported": func() {}},
	})
	_, _, err := socket.ReadMessage()
	var networkError net.Error
	if err == nil || errors.As(err, &networkError) && networkError.Timeout() {
		t.Fatalf("read after an invalid event = %v, want the server to close the stream", err)
	}
	waitForStateEventSubscribers(t, bus, 0)
}

func dialStateEventStream(t *testing.T, bus *eventbus.Bus) *websocket.Conn {
	t.Helper()
	router := httpbridge.NewApp()
	RegisterRoutes(router, &Manager{eventBus: bus})
	server := httptest.NewServer(httpbridge.Handler(router))
	t.Cleanup(server.Close)
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 5 * time.Second
	dialer.Subprotocols = []string{"state-events-test"}
	address := "ws" + strings.TrimPrefix(server.URL, "http") + stateEventStreamTestPath
	socket, _, err := dialer.Dial(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	if err := socket.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return socket
}

func waitForStateEventSubscribers(t *testing.T, bus *eventbus.Bus, want int) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	check := time.NewTicker(time.Millisecond)
	defer check.Stop()
	for bus.SubscriberCount() != want {
		select {
		case <-check.C:
		case <-timeout.C:
			t.Fatalf("event bus has %d subscribers, want %d", bus.SubscriberCount(), want)
		}
	}
}
