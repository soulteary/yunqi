package messages

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelCatalogParsesGeminiResponseAcrossChannelKinds(t *testing.T) {
	raw := []byte(`{"models":[{"name":"models/fixture-gemini"},{"name":"fixture-other"}]}`)
	for _, kind := range []scheduler.ChannelKind{scheduler.ChannelKindGemini, scheduler.ChannelKindResponses} {
		t.Run(string(kind), func(t *testing.T) {
			m := parseModelsResponseForKind(raw, &config.UpstreamConfig{ServiceType: "gemini"}, nil, kind)
			require.Len(t, m, 2)
			assert.Equal(t, "fixture-gemini", m[0].ID)
			assert.Equal(t, "fixture-other", m[1].ID)
			assert.Equal(t, "model", m[0].Object)
			assert.Equal(t, []config.ModelEndpointMetadata{{Type: "gemini", Source: "configured"}}, m[0].EndpointMetadata)
			assert.Empty(t, parseModelsResponseForKind([]byte("{"), nil, nil, kind))
		})
	}
}

func TestModelCatalogDeduplicatesDeclarationsAndKeepsVerifiedMetadata(t *testing.T) {
	probe := config.ModelEndpointMetadata{Type: "chat", Source: "probe", Verified: true}
	declared := config.ModelEndpointMetadata{Type: "chat", Source: "provider_declared"}
	configured := config.ModelEndpointMetadata{Type: "responses", Source: "configured"}
	pendingProbe := config.ModelEndpointMetadata{Type: "chat", Source: "probe"}
	complete := ModelEntry{
		ID: "fixture", Name: "displayed name", Object: "model", Type: "model",
		Created: 1_700_000_000, CreatedAt: "2023-11-14T22:13:20Z",
		OwnedBy: "fixture-provider", LabelOverride: "local label", DisplayName: "provider label",
		EndpointMetadata: []config.ModelEndpointMetadata{configured, probe, pendingProbe, declared, probe},
	}
	discovered := normalizeModelEntries([]ModelEntry{
		{Name: "  fixture  ", Created: complete.Created},
		{},
	}, nil, nil)
	require.Len(t, discovered, 1)
	assert.Equal(t, "fixture", discovered[0].ID)
	assert.Equal(t, complete.CreatedAt, discovered[0].CreatedAt)

	got := mergeModelEntryMetadata(ModelEntry{ID: "fixture", EndpointMetadata: []config.ModelEndpointMetadata{probe}}, complete)
	complete.EndpointMetadata = []config.ModelEndpointMetadata{pendingProbe, probe, declared, configured}
	assert.Equal(t, complete, got)

	entries := enrichModelsForUpstream([]ModelEntry{
		{ID: "fixture", SupportedEndpointTypes: []string{"chat", "chat", "responses"}},
		{ID: "fixture", DisplayName: "observed name"},
		{},
	}, &config.UpstreamConfig{ServiceType: "openai"}, nil)
	require.Len(t, entries, 1)
	assert.Equal(t, "observed name", entries[0].DisplayName)
	assert.Empty(t, entries[0].SupportedEndpointTypes)
	assert.Equal(t, []config.ModelEndpointMetadata{
		{Type: "chat", Source: "configured"},
		declared,
		{Type: "responses", Source: "provider_declared"},
	}, entries[0].EndpointMetadata)
}

func TestModelCatalogSortsCustomVariantsAndChoosesFamilyDefaults(t *testing.T) {
	order := []string{
		"example-fable-preview", "example-mythos-preview", "example-opus-preview", "example-sonnet-preview",
		"example-haiku-preview", "kimi-k3-256k-preview", "k3[64k]",
		"kimi-k2.7-code-preview", "kimi-k2.7-code-highspeed-preview", "glm-5-plus", "glm-4-plus", "mimo-v2.5-pro-preview",
		"mimo-v2.5-preview", "unknown-preview",
	}
	unsorted := make([]ModelEntry, 0, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		unsorted = append(unsorted, ModelEntry{ID: order[i]})
	}
	entries := mergeModels(enrichModelsForUpstream(unsorted, nil, nil))
	require.Len(t, entries, len(order))
	for i := range entries {
		assert.Equal(t, order[i], entries[i].ID)
	}
	assert.Equal(t, "fable", entries[0].AnthropicFamilyTier)
	assert.Equal(t, "mythos", entries[1].AnthropicFamilyTier)
	assert.Equal(t, "haiku", entries[4].AnthropicFamilyTier)
	response := buildModelsResponse(entries)
	assert.True(t, response.Data[0].IsFamilyDefault)
	assert.True(t, response.Data[1].IsFamilyDefault)
	assert.False(t, response.Data[len(entries)-1].IsFamilyDefault)
	assert.Equal(t, order[0], response.FirstID)
	assert.Equal(t, order[len(order)-1], response.LastID)
}
