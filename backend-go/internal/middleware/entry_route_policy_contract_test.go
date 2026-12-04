package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyEntryKeyPolicyAppliesToModelsChannelsAndPeerAddress(t *testing.T) {
	const key = "fixture-managed-access-key"
	expired := time.Unix(1, 0)
	for _, tc := range []struct {
		name, peer, model, channel string
		disabled                   bool
		expiry                     *time.Time
		want                       int
	}{
		{"allowed route", "192.0.2.41:4800", "fixture-model", "fixture-channel", false, nil, http.StatusOK},
		{"bare peer address", "192.0.2.41", "fixture-model", "fixture-channel", false, nil, http.StatusOK},
		{"outside peer network", "198.51.100.8:4800", "fixture-model", "fixture-channel", false, nil, http.StatusForbidden},
		{"outside model scope", "192.0.2.41:4800", "different-model", "fixture-channel", false, nil, http.StatusForbidden},
		{"outside channel scope", "192.0.2.41:4800", "fixture-model", "different-channel", false, nil, http.StatusForbidden},
		{"disabled", "192.0.2.41:4800", "fixture-model", "fixture-channel", true, nil, http.StatusUnauthorized},
		{"expired", "192.0.2.41:4800", "fixture-model", "fixture-channel", false, &expired, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := config.EntryKey{ID: "fixture-entry", PrincipalID: "fixture-principal", Models: []string{"fixture-*"},
				ChannelUIDs: []string{"fixture-channel"}, CIDRs: []string{"192.0.2.0/24"}, Disabled: tc.disabled, ExpiresAt: tc.expiry}
			env := &config.EnvConfig{ProxyAccessKey: key, ManagedProxyKeyLookup: func(provided string) (config.EntryKey, bool) {
				return policy, provided == key
			}}
			app := httpbridge.NewApp()
			app.Post("/v1/messages", ProxyAuthMiddleware(env), func(c fiber.Ctx) error {
				if !AuthorizeProxyModel(c, tc.model) || !AuthorizeProxyRoute(c, env, tc.model, tc.channel) {
					return nil
				}
				mask, _ := httpbridge.Value(c, ContextKeyProxyKeyMask)
				httpbridge.JSON(c, http.StatusOK, fiber.Map{"principal": GetPrincipalID(c), "mask": mask})
				return nil
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			req.Header.Set("X-Api-Key", key)
			req.RemoteAddr = tc.peer
			got := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(got, req)
			require.Equal(t, tc.want, got.Code, got.Body.String())
			if tc.want == http.StatusOK {
				assert.JSONEq(t, `{"principal":"principal:fixture-principal","mask":"entry:fixture-entry"}`, got.Body.String())
			} else if tc.want == http.StatusUnauthorized {
				assert.JSONEq(t, `{"error":"Invalid proxy access key"}`, got.Body.String())
			} else {
				assert.JSONEq(t, `{"error":"entry_key_policy_denied"}`, got.Body.String())
			}
			assert.NotContains(t, got.Body.String(), key)
		})
	}
}

func TestScopedProxyEntryKeyRestrictsMetadataAndMemoryEndpoints(t *testing.T) {
	const key = "fixture-managed-access-key"
	for _, tc := range []struct {
		path    string
		channel bool
		want    int
	}{
		{"/v1/models", false, http.StatusForbidden},
		{"/v1/models/fixture-model", false, http.StatusOK},
		{"/v1/models/other-model", false, http.StatusForbidden},
		{"/v1/models/fixture-model", true, http.StatusForbidden},
		{"/v1/alpha/session", false, http.StatusForbidden},
	} {
		t.Run(tc.path+http.StatusText(tc.want), func(t *testing.T) {
			policy := config.EntryKey{ID: "fixture-entry", PrincipalID: "fixture-principal", Models: []string{"fixture-model"}}
			if tc.channel {
				policy.ChannelUIDs = []string{"fixture-channel"}
			}
			env := &config.EnvConfig{ProxyAccessKey: key, ManagedProxyKeyLookup: func(provided string) (config.EntryKey, bool) {
				return policy, provided == key
			}}
			app := httpbridge.NewApp()
			app.Get(tc.path, ProxyAuthMiddleware(env), func(c fiber.Ctx) error {
				httpbridge.Text(c, http.StatusOK, "fixture metadata")
				return nil
			})
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("X-Api-Key", key)
			got := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(got, req)
			require.Equal(t, tc.want, got.Code, got.Body.String())
			if tc.want == http.StatusForbidden {
				assert.NotContains(t, got.Body.String(), "fixture metadata")
			}
		})
	}
}

func TestProxyRouteRevalidatesEntryKeyAfterAuthentication(t *testing.T) {
	const key = "fixture-managed-access-key"
	policy := config.EntryKey{ID: "fixture-entry", PrincipalID: "fixture-principal", Models: []string{"fixture-model"}}
	env := &config.EnvConfig{ProxyAccessKey: key, ManagedProxyKeyLookup: func(provided string) (config.EntryKey, bool) {
		return policy, provided == key
	}}
	app := httpbridge.NewApp()
	app.Post("/v1/messages", ProxyAuthMiddleware(env), func(c fiber.Ctx) error {
		baseline := EntryPolicy(c)
		require.NotNil(t, baseline)
		assert.False(t, baseline.Disabled)
		policy.Disabled = true
		if AuthorizeProxyRoute(c, env, "fixture-model", "fixture-channel") {
			httpbridge.Text(c, http.StatusOK, "fixture upstream should not run")
		}
		return nil
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	got := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(got, req)
	assert.Equal(t, http.StatusForbidden, got.Code)
	assert.JSONEq(t, `{"error":"entry_key_policy_denied"}`, got.Body.String())
}
