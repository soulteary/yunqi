package responses

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestResponsesWebSocketRouteRequiresAnUpgrade(t *testing.T) {
	app := newResponsesWebSocketTestRouter(t, config.UpstreamConfig{ServiceType: "responses"})
	recorder := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/responses", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET without an upgrade = %d, want HTTP 405", recorder.Code)
	}
}

func TestResponsesWebSocketRecoversFromMalformedFirstCreateFrame(t *testing.T) {
	conn := dialFrameContractFixture(t)
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{")); err != nil {
		t.Fatal(err)
	}
	assertWebSocketFrameError(t, conn, "invalid_request")
	writeWebSocketFixtureWarmup(t, conn)
}

func TestResponsesWebSocketReportsBinaryFrameBeforeAndAfterWarmup(t *testing.T) {
	for _, warmup := range []bool{false, true} {
		name := "first frame"
		if warmup {
			name = "after warmup"
		}
		t.Run(name, func(t *testing.T) {
			conn := dialFrameContractFixture(t)
			if warmup {
				writeWebSocketFixtureWarmup(t, conn)
			}
			if err := conn.WriteMessage(websocket.BinaryMessage, []byte("fixture binary frame")); err != nil {
				t.Fatal(err)
			}
			assertWebSocketFrameError(t, conn, "invalid_message_type")
			if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseUnsupportedData) {
				t.Fatalf("binary frame close error = %v, want unsupported-data close", err)
			}
		})
	}
}

func dialFrameContractFixture(t *testing.T) *websocket.Conn {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("validation or warmup reached upstream: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(upstream.Close)
	app := newResponsesWebSocketTestRouter(t, config.UpstreamConfig{
		BaseURL: upstream.URL, ServiceType: "responses", Status: "active", APIKeys: []string{"frame-fixture-key"},
	})
	proxy := httptest.NewServer(httpbridge.Handler(app))
	t.Cleanup(proxy.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http")+"/v1/responses",
		http.Header{"X-Api-Key": {"secret-key"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func writeWebSocketFixtureWarmup(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"fixture-model","input":"warm up","generate":false}`)); err != nil {
		t.Fatal(err)
	}
	readWebSocketJSONUntilType(t, conn, "response.completed")
}

func assertWebSocketFrameError(t *testing.T, conn *websocket.Conn, want string) {
	t.Helper()
	event := readWebSocketJSONUntilType(t, conn, "error")
	content, _ := event["error"].(map[string]interface{})
	if event["status_code"] != float64(http.StatusBadRequest) || content["code"] != want {
		t.Fatalf("frame error = %+v, want HTTP 400 with %q", event, want)
	}
}
