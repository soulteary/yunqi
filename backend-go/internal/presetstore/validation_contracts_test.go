package presetstore

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateModelRegistryRejectsMalformedCapabilityLimits(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(*ModelRegistryCapabilityPreset)
	}{
		{"missing patterns", "patterns", func(c *ModelRegistryCapabilityPreset) { c.Patterns = nil }},
		{"blank pattern", "patterns[0]", func(c *ModelRegistryCapabilityPreset) { c.Patterns[0] = " " }},
		{"invalid pattern", "patterns[0]", func(c *ModelRegistryCapabilityPreset) { c.Patterns[0] = "re:(" }},
		{"negative context window", "contextWindowTokens", func(c *ModelRegistryCapabilityPreset) { c.ContextWindowTokens = -1 }},
		{"negative context tier", "contextWindowTiers[0]", func(c *ModelRegistryCapabilityPreset) { c.ContextWindowTiers = []int{-1} }},
		{"negative output max", "maxOutputTokens", func(c *ModelRegistryCapabilityPreset) { c.MaxOutputTokens = -1 }},
		{"negative default output", "defaultOutputTokens", func(c *ModelRegistryCapabilityPreset) { c.DefaultOutputTokens = -1 }},
		{"negative recommended output", "recommendedOutputTokens", func(c *ModelRegistryCapabilityPreset) { c.RecommendedOutputTokens = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := validBundle()
			capability := ModelRegistryCapabilityPreset{Patterns: []string{"fixture-model"}}
			tc.edit(&capability)
			bundle.ModelRegistry = &ModelRegistryPreset{SchemaVersion: 1, UpstreamCapabilities: []ModelRegistryCapabilityPreset{capability}}
			if err := Validate(bundle); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateBuiltinModelManifestReportsInvalidField(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(*BuiltinModelsManifestEntryPreset)
	}{
		{"missing host", "baseUrlPattern", func(m *BuiltinModelsManifestEntryPreset) { m.BaseURLPattern = "" }},
		{"scheme", "baseUrlPattern", func(m *BuiltinModelsManifestEntryPreset) { m.BaseURLPattern = "https://provider.test" }},
		{"invalid host", "baseUrlPattern", func(m *BuiltinModelsManifestEntryPreset) { m.BaseURLPattern = "invalid host" }},
		{"unknown service", "serviceType", func(m *BuiltinModelsManifestEntryPreset) { m.ServiceType = "other" }},
		{"missing IDs", "modelIds", func(m *BuiltinModelsManifestEntryPreset) { m.ModelIDs = nil }},
		{"blank ID", "modelIds[0]", func(m *BuiltinModelsManifestEntryPreset) { m.ModelIDs[0] = " " }},
		{"duplicate ID", "modelIds[1]", func(m *BuiltinModelsManifestEntryPreset) { m.ModelIDs = append(m.ModelIDs, m.ModelIDs[0]) }},
		{"blank exclusion", "excludeModelPatterns[0]", func(m *BuiltinModelsManifestEntryPreset) { m.ExcludeModelPatterns = []string{" "} }},
		{"invalid exclusion", "excludeModelPatterns[0]", func(m *BuiltinModelsManifestEntryPreset) { m.ExcludeModelPatterns = []string{"("} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := BuiltinModelsManifestEntryPreset{
				BaseURLPattern: "provider.test/v1", ServiceType: "chat", ModelIDs: []string{"fixture-model"},
			}
			tc.edit(&entry)
			bundle := validBundle()
			bundle.BuiltinModelsManifests = &BuiltinModelsManifestPreset{
				SchemaVersion: 1, Manifests: []BuiltinModelsManifestEntryPreset{entry},
			}
			if err := Validate(bundle); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateChannelPresetRejectsInvalidCollections(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"missing messages collection", "", "channelPresets.claudeMessages"},
		{"invalid JSON", "{", "channelPresets.claudeMessages"},
		{"unexpected schema", `{"schemaVersion":8}`, "channelPresets.claudeMessages.schemaVersion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := validBundle()
			bundle.ChannelPresets = &ChannelPresetsPreset{
				SchemaVersion: 1, Collections: map[string]json.RawMessage{"claudeMessages": json.RawMessage(tc.raw)},
			}
			if err := Validate(bundle); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
}
