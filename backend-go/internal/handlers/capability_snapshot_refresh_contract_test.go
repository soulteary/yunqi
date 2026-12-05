package handlers

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapabilitySnapshotRefreshRetainsCurrentProbeResults(t *testing.T) {
	manager := newCapabilityManagementFixture(t, []config.UpstreamConfig{
		{Name: "fixture", ServiceType: "claude", BaseURL: "https://probe-fixture.example", APIKeys: []string{"fixture-key"}},
	})
	channel := manager.GetConfig().Upstream[0]
	identity := resolveCapabilityIdentityKey(&channel)
	probeModels, err := getCapabilityProbeModels("chat")
	require.NoError(t, err)
	require.NotEmpty(t, probeModels)
	model := probeModels[0]
	job := &CapabilityTestJob{
		JobID: newCapabilityJobID(), ChannelKind: "messages", SourceType: "claude",
		Tests: []CapabilityProtocolJobResult{
			{
				Protocol: "chat->messages", Lifecycle: CapabilityLifecycleDone, Outcome: CapabilityOutcomeSuccess,
				ModelResults: []CapabilityModelJobResult{
					{Model: model, ActualModel: model, Status: CapabilityModelStatusSuccess},
					{Model: "no-longer-probed", Status: CapabilityModelStatusFailed},
				},
			},
			{Protocol: "gemini->messages"},
			{Protocol: "messages"},
		},
	}
	capabilitySnapshots.replaceFromJob(identity, job)
	t.Cleanup(func() {
		capabilitySnapshots.Lock()
		defer capabilitySnapshots.Unlock()
		delete(capabilitySnapshots.snapshots, identity)
	})

	app := httpbridge.NewApp()
	app.Get("/snapshot/:id", GetCapabilitySnapshot(manager, "messages"))
	page := executeCapabilityManagementRequest(httpbridge.Handler(app), http.MethodGet, "/snapshot/0?sourceTab=chat", "")
	require.Equal(t, http.StatusOK, page.Code, page.Body.String())
	var snapshot CapabilitySnapshot
	require.NoError(t, json.Unmarshal(page.Body.Bytes(), &snapshot))
	converted := findSnapshotTest(&snapshot, "chat->messages")
	require.NotNil(t, converted)
	require.Len(t, converted.ModelResults, len(probeModels))
	assert.Equal(t, len(probeModels), converted.AttemptedModels)
	assert.Equal(t, model, converted.ModelResults[0].Model)
	assert.Equal(t, CapabilityModelStatusSuccess, converted.ModelResults[0].Status)
	assert.Empty(t, converted.ModelResults[0].ActualModel)
	assert.Nil(t, findSnapshotTest(&snapshot, "gemini->messages"))
	assert.NotNil(t, findSnapshotTest(&snapshot, "messages"))

	stored, ok := capabilitySnapshots.get(identity)
	require.True(t, ok)
	storedProtocol := findSnapshotTest(stored, "chat->messages")
	require.NotNil(t, storedProtocol)
	assert.Equal(t, model, storedProtocol.ModelResults[0].ActualModel)
	assert.Equal(t, "no-longer-probed", storedProtocol.ModelResults[1].Model)
}

func TestCapabilityProbeCacheExpiresAndCapsReadRenewal(t *testing.T) {
	const key = "fixture-probe-cache-renewal"
	now := time.Now()
	response := CapabilityTestResponse{TotalDuration: 27}
	setCapabilityCache(key, response)
	t.Cleanup(func() {
		capabilityCache.Lock()
		defer capabilityCache.Unlock()
		delete(capabilityCache.entries, key)
	})

	created := now.Add(-capabilityCacheMaxTTL + 5*time.Minute)
	capabilityCache.Lock()
	capabilityCache.entries[key].createdAt = created
	capabilityCache.entries[key].expiresAt = now.Add(time.Minute)
	capabilityCache.Unlock()

	got, ok := getCapabilityCache(key)
	require.True(t, ok)
	assert.Equal(t, response.TotalDuration, got.TotalDuration)
	capabilityCache.Lock()
	renewed := capabilityCache.entries[key].expiresAt
	capabilityCache.entries[key].expiresAt = now.Add(-time.Minute)
	capabilityCache.Unlock()
	assert.Equal(t, created.Add(capabilityCacheMaxTTL), renewed)

	got, ok = getCapabilityCache(key)
	assert.False(t, ok)
	assert.Nil(t, got)
	capabilityCache.RLock()
	_, exists := capabilityCache.entries[key]
	capabilityCache.RUnlock()
	assert.False(t, exists)
}

func TestCapabilityProbeCacheIdentityChangesWhenTheCredentialPoolChanges(t *testing.T) {
	const primary = "fixture-primary"
	channel := &config.UpstreamConfig{
		ServiceType: "claude", BaseURL: "https://probe-fixture.example",
		APIKeys: []string{primary}, APIKeyConfigs: []config.APIKeyConfig{{Key: primary}},
	}
	assert.Equal(t, primary, capabilityProbeCacheAPIKey(channel, primary))
	channel.APIKeys = append(channel.APIKeys, "fixture-secondary")
	channel.APIKeyConfigs = append(channel.APIKeyConfigs, config.APIKeyConfig{
		Key: "fixture-secondary", BaseURL: "https://secondary.example",
	})
	first := capabilityProbeCacheAPIKey(channel, primary)
	firstIdentity := buildCapabilityIdentityKey(channel)
	assert.NotEqual(t, primary, first)
	channel.APIKeyConfigs[1].BaseURL = "https://new-secondary.example"
	assert.NotEqual(t, first, capabilityProbeCacheAPIKey(channel, primary))
	assert.NotEqual(t, firstIdentity, buildCapabilityIdentityKey(channel))
}
