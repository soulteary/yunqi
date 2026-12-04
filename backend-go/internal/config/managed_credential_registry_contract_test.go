package config

import (
	"reflect"
	"testing"
)

func TestManagedCredentialSyncFillsMissingKeysWithoutReplacingExistingSecrets(t *testing.T) {
	cfg := Config{
		ManagedAccounts: []ManagedAccountConfig{
			{AccountUID: "existing", ProviderID: "fixture-provider", Credentials: []ManagedAccountCredential{
				{CredentialUID: "fill"},
				{CredentialUID: "preserve", APIKey: "original"},
			}},
		},
		Upstream: []UpstreamConfig{
			{AccountUID: "existing", ProviderID: "fixture-provider", AutoManaged: true, APIKeyConfigs: []APIKeyConfig{
				{CredentialUID: "fill", Key: " restored "},
				{CredentialUID: "preserve", Key: "not authoritative"},
				{CredentialUID: "empty", Key: " "},
			}},
		},
		ChatUpstream: []UpstreamConfig{
			{AccountUID: "new", ProviderID: "fixture-provider", AutoManaged: true, APIKeyConfigs: []APIKeyConfig{
				{Key: "fixture-shared"},
			}},
			{AccountUID: "manual", ProviderID: "fixture-provider", APIKeyConfigs: []APIKeyConfig{
				{Key: "manual-key"},
			}},
		},
		ResponsesUpstream: []UpstreamConfig{
			{AccountUID: "new", ProviderID: "fixture-provider", AutoManaged: true, APIKeyConfigs: []APIKeyConfig{
				{Key: "fixture-shared"},
				{CredentialUID: "second", Key: "second-key"},
			}},
		},
	}
	if !syncManagedAccountCredentialsFromChannels(&cfg) {
		t.Fatal("credential registry did not change")
	}
	if len(cfg.ManagedAccounts) != 2 || len(cfg.ManagedAccounts[0].Credentials) != 2 {
		t.Fatalf("unexpected credential inventory: %+v", cfg.ManagedAccounts)
	}
	if account := cfg.ManagedAccounts[0]; account.Credentials[0].APIKey != "restored" || account.Credentials[1].APIKey != "original" {
		t.Fatalf("registry did not preserve canonical keys: %+v", account.Credentials)
	}
	derived := GenerateCredentialUID("new", "fixture-shared")
	account := cfg.ManagedAccounts[1]
	if account.AccountUID != "new" || len(account.Credentials) != 2 ||
		account.Credentials[0].CredentialUID != derived || account.Credentials[1].CredentialUID != "second" ||
		cfg.ChatUpstream[0].APIKeyConfigs[0].CredentialUID != derived ||
		cfg.ResponsesUpstream[0].APIKeyConfigs[0].CredentialUID != derived {
		t.Fatalf("multi-protocol credentials were split or lost: %+v", cfg)
	}
	before := cfg.deepCopy()
	if syncManagedAccountCredentialsFromChannels(&cfg) || !reflect.DeepEqual(cfg, before) {
		t.Fatal("repeated startup changed an already synchronized credential registry")
	}
}
