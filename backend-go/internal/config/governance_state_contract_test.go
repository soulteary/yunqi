package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/entrybudget"
)

func TestPrincipalBudgetMutationNormalizesReplacesAndPersists(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	initial := entrybudget.Policy{PrincipalID: "team", LimitNanoUSD: 1000, RequestCapNanoUSD: 100}
	if err := cm.PutPrincipalBudget(initial); err != nil {
		t.Fatal(err)
	}
	policy, ok := cm.FindPrincipalBudget("principal:team")
	if !ok || policy.Period != "month" || policy.Timezone != "UTC" || policy.MaxRequestSeconds != 1800 {
		t.Fatalf("normalized principal budget was not published: %+v, %t", policy, ok)
	}
	for _, id := range []string{"team", "principal:other", "legacy:team"} {
		if _, ok := cm.FindPrincipalBudget(id); ok {
			t.Fatalf("unrecognized principal %q matched a ledger", id)
		}
	}
	snapshot := cm.PrincipalBudgetsSnapshot()
	snapshot[0].LimitNanoUSD = 1
	policy, ok = cm.FindPrincipalBudget("principal:team")
	if !ok || policy.LimitNanoUSD != initial.LimitNanoUSD {
		t.Fatal("mutating the returned view changed the budget")
	}
	change := initial
	change.LimitNanoUSD = 2000
	ctx := ManagementAuditContext{OperationID: "op_budget_contract", ActorID: "fixture-admin", Action: "budget.update", Resource: "team"}
	if err := cm.PutPrincipalBudgetAudited(ctx, change); err != nil {
		t.Fatal(err)
	}
	assertPersistedPrincipalBudget(t, cm, change, ctx)
}

func assertPersistedPrincipalBudget(t *testing.T, cm *ConfigManager, expected entrybudget.Policy, ctx ManagementAuditContext) {
	t.Helper()
	raw, err := os.ReadFile(cm.configFile)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.PrincipalBudgets) != 1 || stored.PrincipalBudgets[0].LimitNanoUSD != expected.LimitNanoUSD {
		t.Fatalf("budget update did not replace its persisted entry: %v, %v", stored.PrincipalBudgets, err)
	}
	audit := cm.ManagementAuditSnapshot()
	if len(audit.Events) == 0 {
		t.Fatal("budget update did not leave an audit record")
	}
	last := audit.Events[len(audit.Events)-1]
	if last.OperationID != ctx.OperationID || last.ActorID != ctx.ActorID || last.Action != ctx.Action {
		t.Fatalf("budget update lost audit context: %+v", last.ManagementAuditContext)
	}
}

func TestPrincipalBudgetFailedWritesKeepThePriorPolicy(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	cm.CloseWatcher()
	initial := entrybudget.Policy{PrincipalID: "team", LimitNanoUSD: 1000, RequestCapNanoUSD: 100}
	if err := cm.PutPrincipalBudget(initial); err != nil {
		t.Fatal(err)
	}
	invalid := initial
	invalid.Timezone = "Local"
	if err := cm.PutPrincipalBudget(invalid); err == nil || !strings.Contains(err.Error(), "timezone must be explicit") {
		t.Fatalf("invalid time zone reported %v", err)
	}
	before := cm.ManagementAuditSnapshot()
	held := cm.configFile + ".unavailable"
	if err := os.Rename(cm.configFile, held); err != nil {
		t.Fatal(err)
	}
	replacement := initial
	replacement.LimitNanoUSD = 2000
	if err := cm.PutPrincipalBudget(replacement); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed budget update reported %v", err)
	}
	after := cm.ManagementAuditSnapshot()
	if got, ok := cm.FindPrincipalBudget("principal:team"); !ok || got.LimitNanoUSD != initial.LimitNanoUSD || after.NextSequence != before.NextSequence {
		t.Fatalf("failed budget update replaced the prior policy or audit head: %+v", got)
	}
	if err := os.Rename(held, cm.configFile); err != nil {
		t.Fatal(err)
	}
	if err := cm.PutPrincipalBudget(replacement); err != nil {
		t.Fatalf("budget could not retry after config was available: %v", err)
	}
}

func TestPrincipalBudgetLimitStillAllowsUpdatingAnExistingPrincipal(t *testing.T) {
	const maxPolicies = 4096
	initial := Config{PrincipalBudgets: make([]entrybudget.Policy, maxPolicies)}
	for i := range initial.PrincipalBudgets {
		initial.PrincipalBudgets[i] = entrybudget.Policy{PrincipalID: fmt.Sprintf("team-%d", i), LimitNanoUSD: 1000, RequestCapNanoUSD: 100}
	}
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	cm := newTestConfigManager(t, string(raw))
	if err := cm.PutPrincipalBudget(entrybudget.Policy{PrincipalID: "extra", LimitNanoUSD: 1000, RequestCapNanoUSD: 100}); err == nil || !strings.Contains(err.Error(), "principal budget limit reached") {
		t.Fatalf("principal limit returned %v", err)
	}
	if _, ok := cm.FindPrincipalBudget("principal:extra"); ok {
		t.Fatal("rejected principal appeared in the budget configuration")
	}
	changed := initial.PrincipalBudgets[0]
	changed.LimitNanoUSD = 2000
	if err := cm.PutPrincipalBudget(changed); err != nil {
		t.Fatalf("capacity prevented updating an existing principal: %v", err)
	}
	policy, ok := cm.FindPrincipalBudget("principal:team-0")
	if !ok || policy.LimitNanoUSD != 2000 || len(cm.PrincipalBudgetsSnapshot()) != maxPolicies {
		t.Fatalf("capacity update changed the policy set: %+v, %t", policy, ok)
	}
}

func TestAdminCredentialRotationRejectsInvalidChangesWithoutDisablingTheOldKey(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	now := time.Date(2026, 1, 10, 4, 0, 0, 0, time.UTC)
	expiry := now.Add(time.Hour)
	const currentRaw = "fixture-management-current"
	old := AdminCredential{ID: "current", ActorID: "operator", Role: "operator", KeyHash: EntryKeyHash(currentRaw), ChannelUIDs: []string{"owned"}, ExpiresAt: &expiry}
	if err := cm.PutAdminCredential(old, ""); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cm.configFile)
	if err != nil {
		t.Fatal(err)
	}
	fresh := old
	fresh.ID = "replacement"
	fresh.KeyHash = EntryKeyHash("fixture-management-replacement")
	assertRejectedAdminRotations(t, cm, old, fresh)
	if got, ok := cm.FindAdminCredential(currentRaw); !ok || !got.ValidNow(now) || got.ValidNow(expiry) {
		t.Fatalf("invalid rotation disabled the current credential or changed its expiration: valid=%t", ok && got.ValidNow(now))
	}
	if after, err := os.ReadFile(cm.configFile); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("rejected rotations changed persisted credentials: %v", err)
	}
	if err := cm.PutAdminCredential(fresh, old.ID); err != nil {
		t.Fatal(err)
	}
	if got, ok := cm.FindAdminCredential(currentRaw); !ok || !got.Disabled {
		t.Fatal("successful rotation did not retire the original credential")
	}
	if active, ok := cm.FindAdminCredential("fixture-management-replacement"); !ok || !active.ValidNow(now) || active.ActorID != old.ActorID {
		t.Fatalf("replacement did not retain its verified actor: found=%t", ok)
	}
}

func assertRejectedAdminRotations(t *testing.T, cm *ConfigManager, old, newKey AdminCredential) {
	t.Helper()
	for _, tt := range []struct {
		name, from, want string
		mutate           func(*AdminCredential)
	}{
		{"same identity", old.ID, "fresh credential identity", func(key *AdminCredential) { key.ID = old.ID }},
		{"unknown source", "missing", "rotation source missing", func(*AdminCredential) {}},
		{"changed actor", old.ID, "rotation must retain actor", func(key *AdminCredential) { key.ActorID = "unrelated" }},
		{"duplicate key", "", "credential already enrolled", func(key *AdminCredential) { key.KeyHash = old.KeyHash }},
		{"replace protected digest", "", "credential identity is immutable", func(key *AdminCredential) { key.ID = old.ID }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate := newKey
			tt.mutate(&candidate)
			if err := cm.PutAdminCredential(candidate, tt.from); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("invalid rotation reported %v, want %q", err, tt.want)
			}
		})
	}
}

func TestEntryKeyRotationChecksIdentityDigestAndPrincipal(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	const raw = "fixture-entry-current"
	key := EntryKey{ID: "current", KeyHash: EntryKeyHash(raw), PrincipalID: "team", ChannelUIDs: []string{"owned"}}
	if err := cm.PutEntryKey(key, ""); err != nil {
		t.Fatal(err)
	}
	other := key
	other.ID = "replacement"
	other.KeyHash = EntryKeyHash("fixture-entry-replacement")
	for _, tt := range []struct {
		id, from, digest, principal, want string
	}{
		{key.ID, key.ID, other.KeyHash, key.PrincipalID, "requires a new key identity"},
		{other.ID, key.ID, other.KeyHash, "wrong", "rotation must retain principal"},
		{other.ID, "missing", other.KeyHash, key.PrincipalID, "rotation source missing"},
		{other.ID, "", key.KeyHash, key.PrincipalID, "key digest already enrolled"},
		{key.ID, "", other.KeyHash, key.PrincipalID, "use rotation to replace a key digest"},
	} {
		trial := EntryKey{ID: tt.id, KeyHash: tt.digest, PrincipalID: tt.principal}
		if err := cm.PutEntryKey(trial, tt.from); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("invalid key rotation reported %v, want %q", err, tt.want)
		}
	}
	current, ok := cm.FindEntryKey(raw)
	if !ok || current.Disabled || !current.AllowsChannel("owned") || current.AllowsChannel("other") {
		t.Fatalf("invalid rotation changed the enrolled key: found=%t", ok)
	}
}

func TestSystemHeaderCacheRetainsIndependentAttemptsAndDiscardsStaleSelections(t *testing.T) {
	cache := NewSystemHeaderFilterCache()
	const channel, key, model = "upstream", "synthetic-digest", "fixture-model"
	if got := cache.Get(channel, key, model); got != nil {
		t.Fatal("unseen cache key returned a selection")
	}
	cache.RecordFailure(channel, key, model, "initial attempt")
	cache.Set(channel, key, model, 2)
	cache.Set(channel, key, model, 3)
	cache.RecordFailure(channel, key, "unrelated-model", "isolated failure")
	got := cache.Get(channel, key, model)
	if got == nil || got.Level != 3 || got.SuccessCount != 2 || got.FailureCount != 1 || got.LastError != "" {
		t.Fatalf("cache history did not record its successful selection: %+v", got)
	}
	got.Level = 0
	if cached := cache.Get(channel, key, model); cached == nil || cached.Level != 3 {
		t.Fatal("cache result aliases mutable state")
	}
	cache.mu.Lock()
	cache.cache[GenerateCacheKey(channel, key, model)].DetectedAt = time.Now().Add(-25 * time.Hour)
	cache.mu.Unlock()
	if cache.Get(channel, key, model) != nil || cache.Get(channel, key, "unrelated-model") == nil || cache.Size() != 2 {
		t.Fatal("expired selection changed unrelated cache history")
	}
	cache.Clear()
	if cache.Size() != 0 || cache.Get(channel, key, "unrelated-model") != nil {
		t.Fatal("cache clear retained a previous selection")
	}
}
