package autopilot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/utils"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryResolvesCredentialsWithinTheirOwningAccount(t *testing.T) {
	const account, credential, key = "fixture-account", "fixture-credential", "fixture-account-key"
	const otherCredential = "fixture-other-credential"
	manager, cleanup := createTestConfigManager(t, config.Config{
		ManagedAccounts: []config.ManagedAccountConfig{
			{AccountUID: account, ProviderID: "mimo", Credentials: []config.ManagedAccountCredential{{CredentialUID: credential, APIKey: key}}},
			{AccountUID: "fixture-other", ProviderID: "compshare", Credentials: []config.ManagedAccountCredential{{CredentialUID: otherCredential, APIKey: "fixture-other-key"}}},
		},
		Upstream: []config.UpstreamConfig{
			{AccountUID: account, ChannelUID: "fixture-route", ProviderID: "mimo", BaseURL: "https://fixture-route.invalid", ServiceType: "claude", AutoManaged: true, APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: credential}}},
			{AccountUID: "fixture-other", ChannelUID: "fixture-other-route", ProviderID: "compshare", BaseURL: "https://fixture-other-route.invalid", ServiceType: "claude", AutoManaged: true, APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: otherCredential}}},
		},
	})
	t.Cleanup(cleanup)
	runner := &AutoDiscoveryRunner{}
	upstream := &config.UpstreamConfig{AccountUID: account, AutoManaged: true, APIKeyConfigs: []config.APIKeyConfig{
		{Key: "fixture-local-key", CredentialUID: "fixture-local-id"}, {},
		{CredentialUID: otherCredential}, {CredentialUID: credential}, {CredentialUID: credential},
	}}
	require.Equal(t, []string{"fixture-local-key", key}, runner.resolveAutoManagedKeys(upstream, manager))
	require.Equal(t, "fixture-local-id", runner.resolveDiscoveryCredentialUID(upstream, manager, "fixture-local-key"))
	require.Empty(t, runner.resolveDiscoveryCredentialUID(&config.UpstreamConfig{}, manager, key))
	require.Empty(t, runner.resolveDiscoveryCredentialUID(nil, manager, key))
	require.Empty(t, runner.resolveDiscoveryCredentialUID(upstream, manager, " "))
}

func TestDiscoveryRetriesCheckpointWhenEndpointProfileCannotBePersisted(t *testing.T) {
	const uid, key, model = "fixture-resume-channel", "fixture-resume-key", "fixture-model"
	var calls atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected discovery request %s %s", r.Method, r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"id":%q}]}`, model)
	}))
	t.Cleanup(site.Close)
	channel := &config.UpstreamConfig{ChannelUID: uid, BaseURL: site.URL, APIKeys: []string{key}, ServiceType: "openai"}
	tasks, err := NewDiscoveryTaskStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	require.NoError(t, tasks.Start(uid, "fixture-account", "chat"))
	brokenDB := newTestDB(t)
	brokenProfiles, err := NewProfileStoreWithDB(brokenDB)
	require.NoError(t, err)
	require.NoError(t, brokenDB.Close())
	runner := &AutoDiscoveryRunner{client: site.Client(), store: brokenProfiles, taskStore: tasks}
	result := runner.discoverEndpointsWithCheckpoint(t.Context(), uid, channel, nil, nil)
	require.Len(t, result, 1)
	require.True(t, result[0].ProtocolOk)
	running, err := tasks.LoadRunning()
	require.NoError(t, err)
	require.Len(t, running, 1)
	require.Empty(t, running[0].Endpoints)
	require.EqualValues(t, 1, calls.Load())

	profilesDB := newTestDB(t)
	runner.store, err = NewProfileStoreWithDB(profilesDB)
	require.NoError(t, err)
	result = runner.discoverEndpointsWithCheckpoint(t.Context(), uid, channel, nil, running[0].Endpoints)
	require.Len(t, result, 1)
	require.Equal(t, []string{model}, result[0].Models)
	running, err = tasks.LoadRunning()
	require.NoError(t, err)
	require.Len(t, running, 1)
	require.Len(t, running[0].Endpoints, 1)
	checkpoint := running[0].Endpoints[0]
	require.True(t, checkpoint.ProfilePersisted)
	reloaded, err := NewProfileStoreWithDB(profilesDB)
	require.NoError(t, err)
	require.NotNil(t, reloaded.Get(checkpoint.EndpointUID))

	result = runner.discoverEndpointsWithCheckpoint(t.Context(), uid, channel, nil, []CheckpointedEndpoint{checkpoint})
	require.Len(t, result, 1)
	require.Equal(t, []string{model}, result[0].Models)
	require.EqualValues(t, 2, calls.Load())
}

func TestDiscoveryCancellationLeavesRunningCheckpointForRestart(t *testing.T) {
	const uid, key = "fixture-cancel-channel", "fixture-cancel-key"
	const endpoint = "https://unused.invalid"
	store, err := NewDiscoveryTaskStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	require.NoError(t, store.Start(uid, "fixture-account", "chat"))
	keyHash := KeyHashFromAPIKey(key)
	canonical := utils.CanonicalBaseURL(endpoint, "openai")
	checkpoint := CheckpointedEndpoint{
		EndpointUID: GenerateEndpointUID(uid, canonical, keyHash), KeyHash: keyHash,
		BaseURL: canonical, ProtocolOk: true, ProfilePersisted: true, Models: []string{"fixture-model"},
	}
	require.NoError(t, store.UpsertEndpointCheckpoint(uid, checkpoint))
	runner := &AutoDiscoveryRunner{taskStore: store}
	// Without a loaded configuration the persisted task remains available for restart.
	runner.ResumeIncompleteDiscoveries(nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	task := &DiscoveryTask{ChannelUID: uid, Status: DiscoveryStatusRunning, previousCheckpoints: []CheckpointedEndpoint{checkpoint}}
	runner.runDiscovery(ctx, task, &config.UpstreamConfig{ChannelUID: uid, BaseURL: endpoint, APIKeys: []string{key}, ServiceType: "openai"}, nil)
	require.Equal(t, DiscoveryStatusRunning, task.Status)
	require.Nil(t, task.FinishedAt)
	running, err := store.LoadRunning()
	require.NoError(t, err)
	require.Len(t, running, 1)
	require.Len(t, running[0].Endpoints, 1)
	require.Equal(t, checkpoint.EndpointUID, running[0].Endpoints[0].EndpointUID)
	require.True(t, running[0].Endpoints[0].ProfilePersisted)
}
