package autopilot

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestSubscriptionUpdatePersistsMetadataAndRetainsLinkedChannels(t *testing.T) {
	store, router := setupSubRouter(t)
	original := &SubscriptionProfile{
		SubscriptionUID: "profile-metadata", DisplayName: "Before", LinkedChannelUIDs: []string{"channel-link"},
	}
	if err := store.Create(original); err != nil {
		t.Fatal(err)
	}
	const path = "/subscriptions/profile-metadata"
	request := `{"displayName":"After","provider":"openai","originType":"official","originTier":"verified",
		"billingMode":"prepaid_credit","currency":"GBP","balance":123.5,"groupMultipliers":{"main":0.75},
		"notes":"Updated by the account operator","source":"imported","confidence":0.8,
		"billingApiKey":"fixture-billing-key","autoRefreshEnabled":true,"expectedVersion":1}`
	response := performRequest(router, http.MethodPut, path, request)
	if response.Code != http.StatusOK {
		t.Fatalf("update response status=%d: %s", response.Code, response.Body)
	}
	for _, failedUpdate := range []struct {
		path, request string
		status        int
	}{
		{path, `{"displayName":`, http.StatusBadRequest},
		{"/subscriptions/unknown", `{"displayName":"Unknown"}`, http.StatusNotFound},
		{path, `{"displayName":"Stale update","expectedVersion":1}`, http.StatusConflict},
	} {
		result := performRequest(router, http.MethodPut, failedUpdate.path, failedUpdate.request)
		if result.Code != failedUpdate.status {
			t.Errorf("update %s status=%d, want %d: %s", failedUpdate.path, result.Code, failedUpdate.status, result.Body)
		}
	}

	reloaded, err := NewSubscriptionStoreWithDB(store.db)
	if err != nil {
		t.Fatal(err)
	}
	saved := reloaded.Get(original.SubscriptionUID)
	if saved == nil {
		t.Fatal("updated subscription missing after reload")
	}
	assertUpdatedSubscriptionMetadata(t, saved)
	assertUpdatedSubscriptionRevision(t, saved)
}

func assertUpdatedSubscriptionMetadata(t *testing.T, saved *SubscriptionProfile) {
	t.Helper()
	if saved.DisplayName != "After" || saved.Provider != "openai" || saved.OriginType != "official" ||
		saved.OriginTier != "verified" || saved.BillingMode != "prepaid_credit" {
		t.Errorf("unexpected subscription identity metadata: %+v", saved)
	}
	if saved.Currency != "GBP" || saved.Balance != 123.5 || saved.GroupMultipliers["main"] != 0.75 ||
		saved.BillingAPIKey != "fixture-billing-key" || !saved.AutoRefreshEnabled {
		t.Errorf("unexpected subscription billing metadata: %+v", saved)
	}
}

func assertUpdatedSubscriptionRevision(t *testing.T, saved *SubscriptionProfile) {
	t.Helper()
	if saved.Source != "imported" || saved.Confidence != 0.8 || saved.Notes != "Updated by the account operator" ||
		saved.Version != 2 || !slices.Equal(saved.LinkedChannelUIDs, []string{"channel-link"}) {
		t.Errorf("unexpected subscription revision metadata: %+v", saved)
	}
}

func TestManualSubscriptionRefreshPreservesLastBalanceWhenProviderFails(t *testing.T) {
	db := newSubTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	const uid = "profile-refresh"
	if err := store.Create(&SubscriptionProfile{
		SubscriptionUID: uid, Provider: "openai", Currency: "EUR", Balance: 5, BillingAPIKey: "fixture-billing-key",
	}); err != nil {
		t.Fatal(err)
	}
	fetcher := &fakeBalanceFetcher{balance: 74.25}
	registry := NewBalanceFetcherRegistry()
	registry.Register(fetcher)
	now := time.Date(2026, time.January, 18, 12, 0, 0, 0, time.UTC)
	worker := NewSubscriptionRefreshWorker(store, registry, SubscriptionRefreshWorkerConfig{
		DailyBudget: 1, QuietLogs: true, TimeFunc: func() time.Time { return now },
	}, nil)
	router := httpbridge.NewApp()
	RegisterSubscriptionRoutes(router, store, worker)
	path := "/subscriptions/" + uid + "/refresh"

	first := decodeSubscriptionRefreshResult(t, performRequest(router, http.MethodPost, path, ""))
	if !first.Success || first.Balance != 74.25 || first.Currency != "USD" {
		t.Errorf("successful refresh result = %+v", first)
	}

	now = now.Add(time.Minute)
	fetcher.err = errors.New("fixture provider unavailable")
	second := decodeSubscriptionRefreshResult(t, performRequest(router, http.MethodPost, path, ""))
	if second.Success || !strings.Contains(second.ErrorMessage, "fixture provider unavailable") {
		t.Errorf("failed refresh result = %+v", second)
	}
	if got := worker.budget.Remaining(); got != 1 {
		t.Errorf("manual refresh changed the polling budget to %d, want 1", got)
	}
	reloaded, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	checkSubscriptionBalanceAfterFailedRefresh(t, reloaded.Get(uid), now, second.ErrorMessage)
}

func decodeSubscriptionRefreshResult(t *testing.T, response *httptest.ResponseRecorder) SubscriptionRefreshResult {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("refresh response status=%d: %s", response.Code, response.Body)
	}
	var envelope struct {
		Result SubscriptionRefreshResult `json:"refreshResult"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Result
}

func checkSubscriptionBalanceAfterFailedRefresh(t *testing.T, saved *SubscriptionProfile, now time.Time, failure string) {
	t.Helper()
	if saved == nil {
		t.Fatal("subscription missing after refresh and reload")
	}
	if saved.Balance != 74.25 || saved.Currency != "USD" || saved.LastBalanceRefreshError != failure ||
		saved.LastBalanceRefreshAt == nil || !saved.LastBalanceRefreshAt.Equal(now) {
		t.Errorf("persisted subscription balance state = %+v", saved)
	}
}
