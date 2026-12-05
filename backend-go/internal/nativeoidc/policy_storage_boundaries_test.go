package nativeoidc

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNativeOIDCValidatesPolicyAndStorageConfiguration(t *testing.T) {
	valid := config.EnvConfig{
		NativeOIDCIssuer: "https://fixture-idp.invalid", NativeOIDCClientID: "fixture-client",
		NativeOIDCRedirectURL: "https://fixture-console.invalid:8443/auth/oidc/callback",
		NativeOIDCRequiredAMR: "mfa", IdentityProxyConfigLookup: func() config.IdentityProxyConfig { return config.IdentityProxyConfig{} },
	}
	manager, err := New(&valid)
	require.NoError(t, err)
	require.Equal(t, "https://fixture-console.invalid:8443", manager.Origin())
	require.NoError(t, manager.Close())

	oversized := valid
	oversized.NativeOIDCRequiredAMR = strings.Repeat("fixture ", 200)
	manager, err = New(&oversized)
	require.ErrorIs(t, err, errInvalid)
	require.Nil(t, manager)
	missingPolicy := valid
	missingPolicy.IdentityProxyConfigLookup = nil
	manager, err = New(&missingPolicy)
	require.ErrorIs(t, err, errInvalid)
	require.Nil(t, manager)
	store, err := newStorage("unsupported://fixture-store.invalid", "fixture:")
	require.ErrorIs(t, err, errUnavailable)
	require.Nil(t, store)
}

func TestNativeOIDCRejectsIncompleteRequestsAndChangedPolicyBeforeProviderCalls(t *testing.T) {
	manager, provider, _ := fakeProvider(t)
	for _, input := range [][3]string{{"", "fixture-code", "fixture-browser"}, {"fixture-state", "", "fixture-browser"}} {
		cookie, err := manager.Complete(t.Context(), input[0], input[1], input[2])
		require.ErrorIs(t, err, errInvalid)
		require.Empty(t, cookie)
	}
	_, err := manager.Lookup(t.Context(), "invalid fixture cookie")
	require.ErrorIs(t, err, errInvalid)
	manager.env.NativeOIDCRequiredAMR = "hwk"
	url, browser, err := manager.Begin(t.Context())
	require.ErrorIs(t, err, errUnavailable)
	require.Empty(t, url)
	require.Empty(t, browser)
	cookie, err := manager.Complete(t.Context(), "fixture-state", "fixture-code", "fixture-browser")
	require.ErrorIs(t, err, errUnavailable)
	require.Empty(t, cookie)
	require.Zero(t, provider.discoveryCalls)
	require.Zero(t, provider.calls)
}

func TestNativeOIDCLocalStorageRetiresExpiredFlowDuringNextWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, err := newStorage("", "fixture:")
		require.NoError(t, err)
		now := time.Now()
		require.ErrorIs(t, store.put(t.Context(), "fixture-past", "payload", "", now.Unix()), errInvalid)
		require.ErrorIs(t, store.put(t.Context(), "fixture-over-limit", "payload", "", now.Add(301*time.Second).Unix()), errInvalid)
		require.NoError(t, store.put(t.Context(), "fixture-expiring", "old", "", now.Add(time.Second).Unix()))
		time.Sleep(2 * time.Second)
		require.NoError(t, store.put(t.Context(), "fixture-active", "current", "", time.Now().Add(5*time.Minute).Unix()))
		require.NotContains(t, store.local, "fixture-expiring")
		value, err := store.get(t.Context(), "fixture-active", "", true)
		require.NoError(t, err)
		require.Equal(t, "current", value)
	})
}
