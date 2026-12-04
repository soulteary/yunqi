package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type configOverlayLimits struct {
	Enabled bool `json:"enabled"`
	Limit   int  `json:"limit"`
}

type configOverlayFixture struct {
	Defaults  configOverlayLimits  `json:"defaults"`
	Optional  *configOverlayLimits `json:"optional"`
	Untagged  string
	Internal  string `json:"-"`
	unexposed string
}

func TestConfigOverlayMigratesNewPointerFieldsWithoutReplacingOmittedDefaults(t *testing.T) {
	cfg := configOverlayFixture{
		Defaults: configOverlayLimits{Enabled: true, Limit: 12},
		Untagged: "previous", Internal: "retained", unexposed: "private",
	}
	data := []byte(`{"defaults":{"enabled":false},"optional":{"limit":3},"Untagged":"updated","Internal":"ignored","unexposed":"ignored"}`)
	if err := overlayJSONStruct(&cfg, data); err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Enabled || cfg.Defaults.Limit != 12 || cfg.Optional == nil || cfg.Optional.Limit != 3 {
		t.Fatalf("configuration overlay = %+v", cfg)
	}
	if cfg.Untagged != "updated" || cfg.Internal != "retained" || cfg.unexposed != "private" {
		t.Fatalf("field visibility was not preserved: %+v", cfg)
	}
}

func TestConfigOverlayRejectsWrongDocumentsAndReportsNestedFields(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{`[]`, "cannot unmarshal"},
		{`{"defaults":{"limit":"invalid"}}`, "defaults"},
		{`{"optional":{"limit":"invalid"}}`, "optional"},
	} {
		cfg := configOverlayFixture{}
		err := overlayJSONStruct(&cfg, []byte(tc.raw))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("overlay %s = %v, want %q", tc.raw, err, tc.want)
		}
	}
}

func TestConfigReloadRejectsInvalidModelPricingAndRetainsLastSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cm, err := NewConfigManager(path, "")
	require.NoError(t, err)
	cm.CloseWatcher()
	before := cm.GetConfig()

	for _, tc := range []struct{ name, document string }{
		{"global pricing", `{"upstreamModelCapabilities":{"fixture":{"pricing":{"outputPrice":-1}}}}`},
		{"legacy route pricing", `{"chatUpstream":[{"defaultCapability":{"pricing":{"outputPrice":-1}}}]}`},
		{"authoritative protocol pricing", `{"channelsV3":[{"protocols":[{"kind":"chat","upstream":{"defaultCapability":{"pricing":{"outputPrice":-1}}}}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tc.document), 0o600))
			require.ErrorContains(t, cm.loadConfig(), "invalid model pricing")
			require.Equal(t, before, cm.GetConfig())
		})
	}
}

func TestConfigManagerReportsDirectoryReadFailure(t *testing.T) {
	manager, err := NewConfigManager(t.TempDir(), "")
	require.Error(t, err)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, "read", pathErr.Op)
	require.Nil(t, manager)
}
