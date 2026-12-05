package autopilot

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionStoreRestoresValidRowsAlongsideUnreadableProfiles(t *testing.T) {
	t.Setenv("CCX_SECRET_KEY", "fixture-storage-encryption-key")
	const valid = "fixture-valid-subscription"
	const primary, secondary = "fixture-primary-token", "fixture-secondary-token"
	db := newTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	profile := &SubscriptionProfile{
		SubscriptionUID: valid, AccessToken: primary,
		Accounts: []NewApiAccount{{AccountUID: "fixture-secondary", AccessToken: secondary}},
	}
	seedSubscription(t, store, profile)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, row := range []struct{ uid, json string }{
		{"fixture-unreadable-json", `{broken`},
		{"fixture-invalid-primary-token", `{"subscriptionUid":"fixture-invalid-primary-token","accessToken":"$enc$not-base64!"}`},
		{"fixture-short-secondary-token", `{"subscriptionUid":"fixture-short-secondary-token","accounts":[{"accountUid":"fixture-short","accessToken":"$enc$AA=="}]}`},
		{"fixture-invalid-ciphertext", `{"subscriptionUid":"fixture-invalid-ciphertext","accessToken":"$enc$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="}`},
		{"fixture-legacy", `{"subscriptionUid":"fixture-legacy","accessToken":"fixture-legacy-token"}`},
	} {
		_, err := db.Exec(`INSERT INTO autopilot_subscriptions (subscription_uid, profile_json, created_at, updated_at) VALUES (?, ?, ?, ?)`, row.uid, row.json, now, now)
		require.NoError(t, err)
	}
	restored, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	require.Len(t, restored.ListAll(), 2)
	validProfile := restored.Get(valid)
	require.Equal(t, primary, validProfile.AccessToken)
	require.Equal(t, secondary, validProfile.Accounts[0].AccessToken)
	require.Equal(t, "fixture-legacy-token", restored.Get("fixture-legacy").AccessToken)
	for _, uid := range []string{"fixture-unreadable-json", "fixture-invalid-primary-token", "fixture-short-secondary-token", "fixture-invalid-ciphertext"} {
		require.Nil(t, restored.Get(uid))
	}
}

func TestSubscriptionStoreRejectsInvalidMutationsAndPreservesPersistedCredentials(t *testing.T) {
	const uid = "fixture-stable-subscription"
	db := newTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	seedSubscription(t, store, &SubscriptionProfile{
		SubscriptionUID: uid, Accounts: []NewApiAccount{{AccountUID: "fixture-account", AccessToken: "fixture-original-credential"}},
	})
	before := store.Get(uid)
	require.Error(t, store.Patch(uid, nil, nil))
	require.ErrorContains(t, store.Patch(uid, nil, func(profile *SubscriptionProfile) error {
		profile.SubscriptionUID = "fixture-replacement"
		return nil
	}), "subscription_uid")
	store.encryption = &tokenEncryption{secretKey: []byte("invalid-fixture-length")}
	require.ErrorContains(t, store.Patch(uid, nil, func(profile *SubscriptionProfile) error {
		profile.Accounts[0].AccessToken = "fixture-refused-credential"
		return nil
	}), "加密密钥未初始化")
	require.ErrorContains(t, store.Create(&SubscriptionProfile{SubscriptionUID: "fixture-unwritten", AccessToken: "fixture-refused-primary"}), "加密密钥未初始化")
	require.Equal(t, before, store.Get(uid))
	require.Nil(t, store.Get("fixture-unwritten"))

	restored, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	require.Equal(t, before, restored.Get(uid))
	require.Nil(t, restored.Get("fixture-unwritten"))
}

func TestSubscriptionStoreReportsAnUnopenableDatabase(t *testing.T) {
	store, err := NewSubscriptionStore(filepath.Join(t.TempDir(), "missing", "subscriptions.sqlite"))
	require.Nil(t, store)
	require.ErrorContains(t, err, "[SubscriptionStore-Init]")
}

func TestSubscriptionStorePreservesVersionAfterInvalidSnapshotOrStorageFailure(t *testing.T) {
	const uid = "fixture-versioned-subscription"
	db := newTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	seedSubscription(t, store, &SubscriptionProfile{SubscriptionUID: uid, Balance: 23})
	before := store.Get(uid)
	invalid := *before
	invalid.Balance = math.NaN()
	require.ErrorContains(t, store.Update(&invalid), "NaN")
	require.ErrorContains(t, store.Patch(uid, &before.Version, func(profile *SubscriptionProfile) error {
		profile.Balance = math.Inf(1)
		return nil
	}), "Inf")
	canceled := errors.New("fixture canceled update")
	require.ErrorIs(t, store.Patch(uid, &before.Version, func(profile *SubscriptionProfile) error {
		profile.Balance = 99
		return canceled
	}), canceled)
	require.Equal(t, before, store.Get(uid))

	require.NoError(t, db.Close())
	require.ErrorContains(t, store.Delete(uid), "database is closed")
	require.Equal(t, before, store.Get(uid))
}
