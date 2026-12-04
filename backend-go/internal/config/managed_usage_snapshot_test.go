package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVolcengineUsageSnapshotsDetachWindowsAndPlanBuckets(t *testing.T) {
	for _, tc := range []struct {
		name            string
		read            func(*testing.T, *ConfigManager) *VolcengineAccessKeyPair
		includesBuckets bool
	}{
		{
			name: "configuration snapshot", includesBuckets: true,
			read: func(_ *testing.T, manager *ConfigManager) *VolcengineAccessKeyPair {
				return manager.GetConfig().ManagedAccounts[1].Credentials[1].VolcengineAccessKey
			},
		},
		{
			name: "managed credential lookup", includesBuckets: true,
			read: func(t *testing.T, manager *ConfigManager) *VolcengineAccessKeyPair {
				credential, found := manager.GetManagedAccountCredential("account", "usage")
				require.True(t, found)
				return credential.VolcengineAccessKey
			},
		},
		{
			name: "specific usage lookup",
			read: func(_ *testing.T, manager *ConfigManager) *VolcengineAccessKeyPair {
				return &VolcengineAccessKeyPair{Usage: manager.ResolveVolcenginePlanUsage("account", "usage")}
			},
		},
		{
			name: "first usable credential lookup",
			read: func(_ *testing.T, manager *ConfigManager) *VolcengineAccessKeyPair {
				return &VolcengineAccessKeyPair{Usage: manager.ResolveVolcenginePlanUsage("account", "")}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeUsage := func() *VolcenginePlanUsage {
				return &VolcenginePlanUsage{
					FiveHour:  &VolcenginePlanUsageWindow{Used: 20, UsedPercent: new(0.2)},
					Daily:     &VolcenginePlanUsageWindow{Quota: 400},
					Weekly:    &VolcenginePlanUsageWindow{Quota: 800},
					Monthly:   &VolcenginePlanUsageWindow{Quota: 1000, ResetTime: 42},
					FetchedAt: time.Date(2026, time.May, 1, 1, 0, 0, 0, time.UTC),
				}
			}
			manager := &ConfigManager{config: Config{ManagedAccounts: []ManagedAccountConfig{
				{AccountUID: "other"},
				{AccountUID: "account", Credentials: []ManagedAccountCredential{
					{CredentialUID: "without-usage"},
					{CredentialUID: "usage", VolcengineAccessKey: &VolcengineAccessKeyPair{
						Usage: makeUsage(),
						Plans: []VolcenginePlanBucket{
							{Product: "agent_plan", Edition: "team", SeatID: "fixture-seat", Usage: makeUsage()},
							{Product: "coding_plan", Edition: "personal"},
						},
					}},
				}},
			}}}
			require.Nil(t, manager.ResolveVolcenginePlanUsage("account", "without-usage"))
			require.Nil(t, manager.ResolveVolcenginePlanUsage("other", "usage"))
			first := tc.read(t, manager)
			require.NotNil(t, first)
			require.Equal(t, makeUsage(), first.Usage)
			first.Usage.FiveHour.Used = 99
			*first.Usage.FiveHour.UsedPercent = 0.99
			first.Usage.Daily.Quota = 30
			first.Usage.Weekly.Quota = 40
			first.Usage.Monthly.ResetTime = 5
			if tc.includesBuckets {
				require.Len(t, first.Plans, 2)
				first.Plans[0].SeatID = "tampered snapshot"
				first.Plans[0].Usage.Monthly.Used = 99
				*first.Plans[0].Usage.FiveHour.UsedPercent = 0.99
			}
			second := tc.read(t, manager)
			require.Equal(t, makeUsage(), second.Usage)
			if tc.includesBuckets {
				require.Equal(t, "fixture-seat", second.Plans[0].SeatID)
				require.Equal(t, makeUsage(), second.Plans[0].Usage)
				require.Nil(t, second.Plans[1].Usage)
			}
		})
	}
}
