package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestNamedChannelStatusHTTPContract(t *testing.T) {
	audit := config.ManagementAuditContext{OperationID: "fixture-status", ActorID: "admin:fixture"}
	for _, test := range []struct {
		name       string
		path       string
		request    string
		storageErr error
		wantStatus int
		wantBody   map[string]any
		wantCall   bool
	}{
		{"invalid channel", "/channels/invalid", `{"status":"active"}`, nil, 400, map[string]any{"error": "Invalid channel ID"}, false},
		{"invalid body", "/channels/7", `{"status":12}`, nil, 400, map[string]any{"error": "Invalid request body"}, false},
		{"missing channel", "/channels/7", `{"status":"active"}`, errors.New("无效的上游索引: 7"), 404, map[string]any{"error": "Channel not found"}, true},
		{"unsupported transition", "/channels/7", `{"status":"active"}`, errors.New("transition rejected"), 400, map[string]any{"error": "transition rejected"}, true},
		{"committed", "/channels/7", `{"status":"active"}`, nil, 200, map[string]any{"success": true, "message": "Status updated", "status": "active"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			manager := AuditedChannelStatusConfigManagerFunc(func(gotAudit config.ManagementAuditContext, index int, status string) error {
				called = true
				if gotAudit != audit || index != 7 || status != "active" {
					t.Errorf("status mutation got audit %+v, channel %d, status %q", gotAudit, index, status)
				}
				return test.storageErr
			})
			assertChannelManagementResponse(t, NamedChannelStatusHandler(manager, "Status updated"), audit, test.path, test.request, test.wantStatus, test.wantBody)
			if called != test.wantCall {
				t.Errorf("status mutation called = %t; want %t", called, test.wantCall)
			}
		})
	}
}

func TestNamedChannelPromotionHTTPContract(t *testing.T) {
	audit := config.ManagementAuditContext{OperationID: "fixture-promotion", ActorID: "admin:fixture"}
	for _, test := range []struct {
		name         string
		path         string
		request      string
		storageErr   error
		wantStatus   int
		wantBody     map[string]any
		wantCall     bool
		wantDuration time.Duration
	}{
		{"invalid channel", "/channels/invalid", `{"duration":30}`, nil, 400, map[string]any{"error": "Invalid promotion channel"}, false, 0},
		{"invalid body", "/channels/7", `{"duration":"30"}`, nil, 400, map[string]any{"error": "Invalid promotion duration"}, false, 0},
		{"rejected", "/channels/7", `{"duration":30}`, errors.New("promotion rejected"), 400, map[string]any{"error": "promotion rejected"}, true, 30 * time.Second},
		{"cleared", "/channels/7", `{"duration":0}`, nil, 200, map[string]any{"success": true, "message": "Promotion cleared"}, true, 0},
		{"scheduled", "/channels/7", `{"duration":30}`, nil, 200, map[string]any{"success": true, "message": "Promotion scheduled", "duration": float64(30)}, true, 30 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			manager := AuditedPromotionConfigManagerFunc(func(gotAudit config.ManagementAuditContext, index int, duration time.Duration) error {
				called = true
				if gotAudit != audit || index != 7 || duration != test.wantDuration {
					t.Errorf("promotion mutation got audit %+v, channel %d, duration %s", gotAudit, index, duration)
				}
				return test.storageErr
			})
			handler := NamedChannelPromotionHandler(manager, "Invalid promotion channel", "Invalid promotion duration", "Promotion cleared", "Promotion scheduled")
			assertChannelManagementResponse(t, handler, audit, test.path, test.request, test.wantStatus, test.wantBody)
			if called != test.wantCall {
				t.Errorf("promotion mutation called = %t; want %t", called, test.wantCall)
			}
		})
	}
}

func TestChannelManagementRetainsLegacyConfigManagerCallbacks(t *testing.T) {
	statusCalls, promotionCalls := 0, 0
	statusManager := ChannelStatusConfigManagerFunc(func(index int, status string) error {
		statusCalls++
		if index != 4 || status != "disabled" {
			t.Errorf("legacy status callback got channel %d, status %q", index, status)
		}
		return nil
	})
	promotionManager := PromotionConfigManagerFunc(func(index int, duration time.Duration) error {
		promotionCalls++
		if index != 5 || duration != 90*time.Second {
			t.Errorf("legacy promotion callback got channel %d, duration %s", index, duration)
		}
		return nil
	})
	audit := config.ManagementAuditContext{OperationID: "fixture-legacy"}
	assertChannelManagementResponse(t, NamedChannelStatusHandler(statusManager, "Status updated"), audit,
		"/channels/4", `{"status":"disabled"}`, 200, map[string]any{"success": true, "message": "Status updated", "status": "disabled"})
	assertChannelManagementResponse(t, SetChannelPromotion(promotionManager), audit,
		"/channels/5", `{"duration":90}`, 200, map[string]any{"success": true, "message": "渠道促销期已设置", "duration": float64(90)})
	if statusCalls != 1 || promotionCalls != 1 {
		t.Errorf("legacy callbacks got %d status calls and %d promotion calls; want one of each", statusCalls, promotionCalls)
	}
}

func assertChannelManagementResponse(t *testing.T, handler fiber.Handler, audit config.ManagementAuditContext, path, body string, status int, fields map[string]any) {
	t.Helper()
	router := httpbridge.NewApp()
	router.Put("/channels/:id", handler)
	request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(config.WithManagementAudit(request.Context(), audit))
	response := httptest.NewRecorder()
	httpbridge.Handler(router).ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("response status = %d; want %d, response %s", response.Code, status, response.Body)
	}
	var actual map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &actual); err != nil {
		t.Fatal(err)
	}
	if len(actual) != len(fields) {
		t.Errorf("response fields = %v; want %v", actual, fields)
	}
	for name, value := range fields {
		if actual[name] != value {
			t.Errorf("response field %q = %v; want %v", name, actual[name], value)
		}
	}
}
