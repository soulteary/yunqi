package autopilot

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionRoutePersistsMetadataAndRejectsAnOutdatedUpdate(t *testing.T) {
	store := newTestSubscriptionStore(t)
	router := httpbridge.NewApp()
	RegisterSubscriptionRoutes(router, store, nil)
	const path = "/subscriptions/fixture-subscription"
	create := performRequest(router, http.MethodPost, "/subscriptions", `{"subscriptionUid":"fixture-subscription","displayName":"Fixture" }`)
	require.Equal(t, http.StatusCreated, create.Code)
	const accessToken = "fixture-console-token-1234"
	require.NoError(t, store.Patch("fixture-subscription", nil, func(profile *SubscriptionProfile) error {
		profile.AccessToken = accessToken
		return nil
	}))
	original := store.Get("fixture-subscription")
	require.NotNil(t, original)
	require.Equal(t, "manual", original.Source)

	update := performJSONRequest(t, router, http.MethodPut, path, map[string]any{
		"expectedVersion": original.Version,
		"displayName":     "Updated fixture", "provider": "new_api",
		"originType": "relay", "originTier": "third_party", "billingMode": "subscription",
		"currency": "USD", "balance": 12.75, "groupMultipliers": map[string]float64{"standard": 1.2},
		"notes": "fixture notes", "source": "provider_api", "confidence": 0.8,
		"billingApiKey": "fixture-never-expose-in-full", "autoRefreshEnabled": true,
	})
	require.Equal(t, http.StatusOK, update.Code)
	require.NotContains(t, update.Body.String(), accessToken)
	var response SubscriptionItem
	require.NoError(t, json.Unmarshal(update.Body.Bytes(), &response))
	require.Equal(t, "Updated fixture", response.DisplayName)
	require.Equal(t, "new_api", response.Provider)
	require.Equal(t, "relay", response.OriginType)
	require.Equal(t, "third_party", response.OriginTier)
	require.Equal(t, "subscription", response.BillingMode)
	require.Equal(t, "USD", response.Currency)
	require.Equal(t, 12.75, response.Balance)
	require.Equal(t, map[string]float64{"standard": 1.2}, response.GroupMultipliers)
	require.Equal(t, "fixture notes", response.Notes)
	require.Equal(t, "provider_api", response.Source)
	require.Equal(t, 0.8, response.Confidence)
	require.True(t, response.AutoRefreshEnabled)
	require.Equal(t, "****1234", response.AccessTokenMasked)
	require.Equal(t, "fixture-never-expose-in-full", store.Get("fixture-subscription").BillingAPIKey)

	stale := performJSONRequest(t, router, http.MethodPut, path, map[string]any{
		"expectedVersion": original.Version, "displayName": "stale name",
	})
	require.Equal(t, http.StatusConflict, stale.Code)
	require.Equal(t, "Updated fixture", store.Get("fixture-subscription").DisplayName)
}

func TestSubscriptionRouteKeepsMissingLinkTargetsOutOfTheStore(t *testing.T) {
	store := newTestSubscriptionStore(t)
	router := httpbridge.NewApp()
	RegisterSubscriptionRoutes(router, store, nil)
	seedSubscription(t, store, &SubscriptionProfile{SubscriptionUID: "existing", DisplayName: "Fixture subscription"})

	for _, action := range []string{"link", "unlink"} {
		notFound := performRequest(router, http.MethodPost, "/subscriptions/unknown/"+action, `{"channelUid":"fixture-channel"}`)
		require.Equal(t, http.StatusNotFound, notFound.Code)
		invalid := performRequest(router, http.MethodPost, "/subscriptions/existing/"+action, `{`)
		require.Equal(t, http.StatusBadRequest, invalid.Code)
	}

	profile := store.Get("existing")
	require.NotNil(t, profile)
	require.Empty(t, profile.LinkedChannelUIDs)
	require.Nil(t, store.Get("unknown"))
}
