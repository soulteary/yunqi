package config

import (
	"reflect"
	"slices"
	"testing"
)

func TestAuthoritativeReconciliationReportsLegacyMismatchWithoutRewritingRoutes(t *testing.T) {
	makeConfig := func(uid string) Config {
		return Config{
			ChannelAuthoritativeVersion: ChannelV3SchemaVersion,
			ChannelsV3: []ChannelV3{
				{ChannelUID: "logical-a", Protocols: []ChannelProtocolMember{{Kind: "chat", Upstream: UpstreamConfig{ChannelUID: "route-a"}}}},
			},
			ChatUpstream: []UpstreamConfig{{ChannelUID: uid, APIKeys: []string{"fixture-key"}}},
		}
	}
	for _, tc := range []struct {
		name string
		cfg  Config
		want bool
	}{
		{"matching route", makeConfig("route-a"), false},
		{"different route", makeConfig("route-b"), true},
		{"missing route identity", makeConfig(""), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.cfg.deepCopy()
			if changed := reconcileAuthoritativeChannels(&tc.cfg); changed != tc.want {
				t.Fatalf("legacy reconciliation = %t, want %t", changed, tc.want)
			}
			if !reflect.DeepEqual(tc.cfg, before) {
				t.Fatalf("reconciliation rewrote source data: %+v", tc.cfg)
			}
		})
	}
}

func TestRestoreLogicalMetadataKeepsLegacySettingsAndRecoversNewMemberIdentity(t *testing.T) {
	cfg := Config{
		LogicalChannels: []LogicalChannel{
			{LogicalChannelUID: "legacy", Name: "manually retained", Remark: "old remark"},
			{LogicalChannelUID: "current", Name: "obsolete", Remark: "old generation"},
		},
		ChannelsV3: []ChannelV3{
			{ChannelUID: ""},
			{ChannelUID: "legacy", Name: "discarded legacy mirror"},
			{ChannelUID: "current", LogicalMetadataVersion: 1, Remark: "current remark", Protocols: []ChannelProtocolMember{
				{Kind: "chat", Upstream: UpstreamConfig{ChannelUID: "channel-current", LogicalName: "restored", AccountUID: "account-current", BaseURL: "https://current.example.test"}},
			}},
			{ChannelUID: "new", LogicalMetadataVersion: 1, Name: "new channel", Kind: LogicalChannelKindLLM},
		},
	}
	if !restoreLogicalChannelsFromAuthoritative(&cfg) || cfg.LogicalChannelSchemaVersion != LogicalChannelSchemaVersion || len(cfg.LogicalChannels) != 3 {
		t.Fatalf("logical metadata restore = %+v", cfg.LogicalChannels)
	}
	legacy, current, added := cfg.LogicalChannels[0], cfg.LogicalChannels[1], cfg.LogicalChannels[2]
	if legacy.Name != "manually retained" || legacy.Remark != "old remark" {
		t.Fatalf("legacy metadata was overwritten: %+v", legacy)
	}
	if current.Name != "restored" || current.Remark != "current remark" || current.AccountUID != "account-current" ||
		!slices.Equal(current.BaseURLs, []string{"https://current.example.test"}) || current.Kind != LogicalChannelKindLLM {
		t.Fatalf("current member metadata could not be recovered: %+v", current)
	}
	if added.LogicalChannelUID != "new" || added.Name != "new channel" {
		t.Fatalf("missing new authority entry: %+v", added)
	}
}

func TestDiskChannelNameMigrationOnlyRepairsMatchedMirrors(t *testing.T) {
	cfg := Config{
		Channels: []ChannelView{
			{ChannelUID: "older", Name: "old display", SiteIdentity: "  https://primary.example.test  ", Remark: "do not replace"},
			{ChannelUID: "correct", Name: "stable-example-test", BaseURLs: []string{"https://stable.example.test"}},
			{ChannelUID: "unresolved", Name: "no endpoint"},
		},
		ChannelsV3: []ChannelV3{
			{ChannelUID: "older", Name: "out of date", Remark: "keep authority remark"},
			{ChannelUID: "correct", Name: "stable-example-test"},
			{ChannelUID: "unrelated", Name: "not in view"},
		},
		ChatUpstream: []UpstreamConfig{{ChannelUID: "older", Name: "user edit"}},
	}
	if !migrateStaleChannelViewNamesFromDisk(&cfg) {
		t.Fatal("old channel display name was not repaired")
	}
	if got := cfg.Channels[0]; got.Name != "primary-example-test" || got.Remark != "do not replace" {
		t.Fatalf("updated view = %+v", got)
	}
	if !slices.Equal([]string{cfg.ChannelsV3[0].Name, cfg.ChannelsV3[1].Name, cfg.ChannelsV3[2].Name},
		[]string{"primary-example-test", "stable-example-test", "not in view"}) ||
		cfg.ChannelsV3[0].Remark != "keep authority remark" || cfg.ChatUpstream[0].Name != "user edit" ||
		cfg.Channels[2].Name != "no endpoint" {
		t.Fatalf("migration changed data outside stale mirror: %+v", cfg)
	}
	if migrateStaleChannelViewNamesFromDisk(&cfg) {
		t.Fatal("reapplying migration rewrote the same values")
	}
}
