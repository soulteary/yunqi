package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
)

func TestPrincipalBudgetManagementNormalizesMoneyAndPersistsAudit(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	auditStart := len(manager.ManagementAuditSnapshot().Events)
	router := newBudgetRouteFixture(manager, &config.EnvConfig{}, "admin", nil, "")
	request := `{"principalId":"fixture-team","period":"rolling","limitUsd":"2.500000001","requestCapUsd":"0.750000000"}`
	var saved struct {
		Policy budgetPolicyView `json:"policy"`
	}
	readBudgetHTTP(t, router, http.MethodPut, "/budgets", request, 200, &saved)
	if p := saved.Policy; p.PrincipalID != "fixture-team" || p.LimitUSD != "2.500000001" || p.RequestCapUSD != "0.750000000" ||
		p.Timezone != "UTC" || p.RollingSeconds != 86400 || p.MaxRequestSeconds != 1800 {
		t.Errorf("saved normalized policy = %+v", p)
	}
	var listed struct {
		Budgets []budgetPolicyView `json:"budgets"`
	}
	readBudgetHTTP(t, router, http.MethodGet, "/budgets", "", 200, &listed)
	if len(listed.Budgets) != 1 || listed.Budgets[0] != saved.Policy {
		t.Errorf("listed policies = %+v; want one matching %+v", listed.Budgets, saved.Policy)
	}
	assertBudgetHTTPError(t, router, http.MethodPut, "/budgets", `{`, 400, "invalid_budget_policy")
	assertBudgetHTTPError(t, router, http.MethodPut, "/budgets", `{"principalId":"fixture-team","limitUsd":"-2","requestCapUsd":"0.75"}`, 400, "invalid_budget_policy")
	assertBudgetHTTPError(t, router, http.MethodGet, "/budgets/not-configured", "", 404, "budget_not_found")
	events := manager.ManagementAuditSnapshot().Events
	if len(events) != auditStart+1 {
		t.Fatalf("budget operations added %d audit events; want one", len(events)-auditStart)
	}
	if event := events[auditStart]; event.OperationID != "op_budget_fixture" || event.Outcome != "committed" || event.BeforeDigest == event.AfterDigest {
		t.Errorf("budget audit event = %+v; want a committed change for the update", event)
	}
}

func TestPrincipalBudgetViewsSeparateCallerSnapshotFromAdminHistory(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	budget := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { _ = budget.Close() })
	policy := seedBudgetRouteLedger(t, manager, budget)
	env := &config.EnvConfig{BudgetManager: budget}
	admin := newBudgetRouteFixture(manager, env, "admin", nil, "")
	caller := newBudgetRouteFixture(manager, env, "", nil, "principal:"+policy.PrincipalID)
	var history, snapshot struct {
		Budgeted  bool                        `json:"budgeted"`
		Reserved  string                      `json:"reservedUsd"`
		Remaining string                      `json:"remainingUsd"`
		Requests  []entrybudget.RequestRecord `json:"requests"`
	}
	readBudgetHTTP(t, admin, http.MethodGet, "/budgets/fixture-team", "", 200, &history)
	readBudgetHTTP(t, caller, http.MethodGet, "/me/budget", "", 200, &snapshot)
	if !history.Budgeted || !snapshot.Budgeted || history.Reserved != "0.125000001" || snapshot.Reserved != history.Reserved ||
		history.Remaining != "1.874999999" || snapshot.Remaining != history.Remaining {
		t.Errorf("reserve calculation in admin view %+v and caller view %+v", history, snapshot)
	}
	if len(history.Requests) != 1 || history.Requests[0].ID != "fixture-request" || len(snapshot.Requests) != 0 {
		t.Errorf("admin request history = %+v; caller request history = %+v", history.Requests, snapshot.Requests)
	}
	var detail struct {
		Attempts []entrybudget.AttemptRecord `json:"attempts"`
	}
	readBudgetHTTP(t, admin, http.MethodGet, "/budgets/fixture-team/requests/fixture-request", "", 200, &detail)
	if len(detail.Attempts) != 1 || detail.Attempts[0].QuotedNanoUSD != 125000001 || detail.Attempts[0].PricingVersion != "fixture-v1" {
		t.Errorf("request attempt details = %+v", detail.Attempts)
	}
	assertBudgetHTTPError(t, admin, http.MethodGet, "/budgets/other-team/requests/fixture-request", "", 404, "budget_request_not_found")
}

func TestPrincipalBudgetRoutesReportPermissionsAndUnavailableLedger(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	if err := manager.PutPrincipalBudget(entrybudget.Policy{PrincipalID: "fixture-team", LimitNanoUSD: 1, RequestCapNanoUSD: 1}); err != nil {
		t.Fatal(err)
	}
	scoped := newBudgetRouteFixture(manager, &config.EnvConfig{}, "admin", []string{"fixture-channel"}, "")
	assertBudgetHTTPError(t, scoped, http.MethodGet, "/budgets", "", 403, "admin_permission_denied")
	assertBudgetHTTPError(t, scoped, http.MethodGet, "/budgets/fixture-team/requests/fixture-request", "", 403, "admin_permission_denied")
	for _, route := range []string{"/budgets/fixture-team", "/budgets/fixture-team/requests/fixture-request", "/me/budget"} {
		router := newBudgetRouteFixture(manager, &config.EnvConfig{}, "admin", nil, "principal:fixture-team")
		assertBudgetHTTPError(t, router, http.MethodGet, route, "", 503, "entry_budget_unavailable")
	}
	closed := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.db"))
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	router := newBudgetRouteFixture(manager, &config.EnvConfig{BudgetManager: closed}, "", nil, "principal:fixture-team")
	assertBudgetHTTPError(t, router, http.MethodGet, "/me/budget", "", 503, "entry_budget_unavailable")
	unconfigured := newBudgetRouteFixture(manager, &config.EnvConfig{}, "", nil, "principal:unconfigured")
	var fallback struct {
		Budgeted        bool `json:"budgeted"`
		StablePrincipal bool `json:"stablePrincipal"`
	}
	readBudgetHTTP(t, unconfigured, http.MethodGet, "/me/budget", "", 200, &fallback)
	if fallback.Budgeted || !fallback.StablePrincipal {
		t.Errorf("unconfigured budget view = %+v", fallback)
	}
}

func seedBudgetRouteLedger(t *testing.T, manager *config.ConfigManager, budget *entrybudget.Manager) entrybudget.Policy {
	t.Helper()
	policy, err := (entrybudget.Policy{PrincipalID: "fixture-team", Period: "lifetime", LimitNanoUSD: 2_000_000_000, RequestCapNanoUSD: 200_000_000}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.PutPrincipalBudget(policy); err != nil {
		t.Fatal(err)
	}
	other := policy
	other.PrincipalID = "other-team"
	if err := manager.PutPrincipalBudget(other); err != nil {
		t.Fatal(err)
	}
	store, err := budget.Store()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.Start(t.Context(), policy, "fixture-request", now); err != nil {
		t.Fatal(err)
	}
	quote := entrybudget.AttemptQuote{ID: "fixture-attempt", Model: "fixture-model", Amount: 125000001,
		ChannelUID: "fixture-channel", PricingVersion: "fixture-v1", Pricing: json.RawMessage(`{"unit":"fixture"}`)}
	if err := store.Reserve(t.Context(), policy, "fixture-request", quote, now); err != nil {
		t.Fatal(err)
	}
	return policy
}

func newBudgetRouteFixture(manager *config.ConfigManager, env *config.EnvConfig, role string, scope []string, principal string) http.Handler {
	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-admin", Role: role, ChannelUIDs: scope})
		httpbridge.SetValue(c, middleware.ContextKeyPrincipalID, principal)
		return c.Next()
	})
	RegisterPrincipalBudgetRoutes(app, env, manager)
	app.Get("/me/budget", CallerBudgetHandler(env, manager))
	return httpbridge.Handler(app)
}

func assertBudgetHTTPError(t *testing.T, router http.Handler, method, path, body string, status int, message string) {
	t.Helper()
	var payload struct {
		Error string `json:"error"`
	}
	readBudgetHTTP(t, router, method, path, body, status, &payload)
	if payload.Error != message {
		t.Errorf("%s %s error = %q; want %q", method, path, payload.Error, message)
	}
}

func readBudgetHTTP(t *testing.T, router http.Handler, method, path, body string, status int, payload any) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	audit := config.ManagementAuditContext{OperationID: "op_budget_fixture", ActorID: "fixture-admin", Action: "configure budgets"}
	request = request.WithContext(config.WithManagementAudit(request.Context(), audit))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s %s = %d %s; want %d", method, path, response.Code, response.Body, status)
	}
	if err := json.Unmarshal(response.Body.Bytes(), payload); err != nil {
		t.Fatalf("%s %s response: %v", method, path, err)
	}
}
