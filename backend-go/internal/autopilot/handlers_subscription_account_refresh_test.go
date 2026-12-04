package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
)

const refreshAccountSubscriptionUID = "sub-refresh-accounts"

func TestRefreshSubscriptionAccountUpdatesOnlyTheSelectedAccount(t *testing.T) {
	db := newTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	provider := &subscriptionAccountRefreshProvider{store: store}
	site := httptest.NewServer(provider.serve(t))
	defer site.Close()
	if err := store.Create(&SubscriptionProfile{
		SubscriptionUID: refreshAccountSubscriptionUID,
		Provider:        "new_api", BaseURL: site.URL, ProxyPreferDirect: true,
		Accounts: []NewApiAccount{
			{AccountUID: "first", UserID: "7", AccessToken: "fixture-first-token", Status: "active", Balance: 30},
			{AccountUID: "second", UserID: "42", AccessToken: "fixture-second-token", AuthTokenMode: NewApiAuthModeBearer, Status: "active", Balance: 5},
		},
	}); err != nil {
		t.Fatal(err)
	}
	router := setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store})
	handler := httpbridge.Handler(router)
	checkSubscriptionAccountRefreshResponse(t, handler, "missing", http.StatusNotFound)
	fresh := checkSubscriptionAccountRefreshResponse(t, handler, "second", http.StatusOK)
	var account NewApiAccountItem
	if err := json.Unmarshal(fresh, &account); err != nil {
		t.Fatal(err)
	}
	if account.AccountUID != "second" || account.Status != "active" ||
		account.AccessTokenMasked != "****oken" || account.Balance != 2700 {
		t.Errorf("refreshed account data = %+v", account)
	}

	provider.mode.Store(refreshAccountProviderUnavailable)
	checkSubscriptionAccountRefreshResponse(t, handler, "second", http.StatusBadGateway)
	reloaded, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	checkSubscriptionAccountRefreshPersistence(t, reloaded.Get(refreshAccountSubscriptionUID))

	provider.mode.Store(refreshAccountRemoveBeforeReply)
	checkSubscriptionAccountRefreshResponse(t, handler, "second", http.StatusNotFound)
	if got := store.Get(refreshAccountSubscriptionUID); got == nil || len(got.Accounts) != 1 || got.Accounts[0].AccountUID != "first" {
		t.Error("refresh with an independently removed account changed the remaining accounts")
	}
	if got := provider.calls.Load(); got != 3 {
		t.Errorf("provider calls = %d, want three requests for the existing account", got)
	}
}

const (
	refreshAccountProviderUnavailable int32 = 1
	refreshAccountRemoveBeforeReply   int32 = 2
)

type subscriptionAccountRefreshProvider struct {
	store *SubscriptionStore
	mode  atomic.Int32
	calls atomic.Int32
}

func (p *subscriptionAccountRefreshProvider) serve(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, request *http.Request) {
		p.calls.Add(1)
		if request.Method != http.MethodGet || request.URL.Path != "/api/user/self" ||
			request.Header.Get("New-Api-User") != "42" || request.Header.Get("Authorization") != "Bearer fixture-second-token" {
			t.Errorf("provider received the wrong account request: method=%s path=%s", request.Method, request.URL.Path)
		}
		switch p.mode.Load() {
		case refreshAccountProviderUnavailable:
			http.Error(w, "fixture provider unavailable", http.StatusServiceUnavailable)
			return
		case refreshAccountRemoveBeforeReply:
			err := p.store.Patch(refreshAccountSubscriptionUID, nil, func(profile *SubscriptionProfile) error {
				profile.Accounts = profile.Accounts[:1]
				return nil
			})
			if err != nil {
				t.Error(err)
				http.Error(w, "fixture could not remove account", http.StatusInternalServerError)
				return
			}
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"id":42,"username":"fixture-second","quota":2700}}`))
	}
}

func checkSubscriptionAccountRefreshResponse(t *testing.T, handler http.Handler, accountUID string, status int) []byte {
	t.Helper()
	path := "/api/subscriptions/" + refreshAccountSubscriptionUID + "/accounts/" + accountUID + "/refresh"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
	if response.Code != status {
		t.Fatalf("account refresh %s status=%d, want %d: %s", accountUID, response.Code, status, response.Body)
	}
	if strings.Contains(response.Body.String(), "fixture-second-token") {
		t.Error("account refresh returned the full account token")
	}
	return response.Body.Bytes()
}

func checkSubscriptionAccountRefreshPersistence(t *testing.T, profile *SubscriptionProfile) {
	t.Helper()
	if profile == nil || len(profile.Accounts) != 2 {
		t.Fatalf("persisted account list = %+v", profile)
	}
	first, second := profile.Accounts[0], profile.Accounts[1]
	if first.AccountUID != "first" || first.Balance != 30 || !first.LastCheckedAt.IsZero() {
		t.Error("refresh changed a different account")
	}
	if second.AccountUID != "second" || second.Status != "error" || second.Balance != 2700 || second.LastCheckedAt.IsZero() {
		t.Error("failed provider request did not preserve the second account's balance and stamp its status")
	}
}
