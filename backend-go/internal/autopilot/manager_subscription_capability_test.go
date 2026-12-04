package autopilot

import (
	"slices"
	"strings"
	"testing"
)

func TestManagerPersistsSubscriptionCapabilitiesAndEndpointDrift(t *testing.T) {
	db := newTestDB(t)
	endpoints, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	subscriptions, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	linked := &SubscriptionProfile{
		SubscriptionUID:   "plan-linked",
		LinkedChannelUIDs: []string{"channel-a", "channel-b", "channel-c"},
	}
	idle := &SubscriptionProfile{SubscriptionUID: "plan-idle", LinkedChannelUIDs: []string{"channel-idle"}}
	for _, subscription := range []*SubscriptionProfile{linked, idle} {
		if err := subscriptions.Create(subscription); err != nil {
			t.Fatal(err)
		}
	}

	first := newTestProfile("endpoint-a", "channel-a", "chat", "https://a.example.com")
	first.AvailableModels = []string{"stable"}
	first.SupportsVision = true
	second := newTestProfile("endpoint-b", "channel-b", "chat", "https://b.example.com")
	second.AvailableModels = []string{"stable"}
	second.SupportsVision = true
	divergent := newTestProfile("endpoint-c", "channel-c", "chat", "https://c.example.com")
	divergent.AvailableModels = []string{"preview"}
	unlinked := newTestProfile("endpoint-unlinked", "channel-unlinked", "chat", "https://unlinked.example.com")
	unlinked.AvailableModels = []string{"unrelated"}
	if err := endpoints.Upsert(unlinked); err != nil {
		t.Fatal(err)
	}
	if err := endpoints.Flush(); err != nil {
		t.Fatal(err)
	}

	manager := &Manager{store: endpoints, subscriptionStore: subscriptions}
	manager.updateSubscriptionCapabilities([]*KeyEndpointProfile{first, second, divergent, unlinked})

	reloadedSubscriptions, err := NewSubscriptionStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	checkPersistedSharedCapability(t, reloadedSubscriptions.Get(linked.SubscriptionUID), divergent.EndpointUID)
	if savedIdle := reloadedSubscriptions.Get(idle.SubscriptionUID); savedIdle == nil || savedIdle.SharedCapability != nil {
		t.Errorf("idle subscription after unrelated probes = %#v", savedIdle)
	}

	reloadedEndpoints, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	checkPersistedSubscriptionEndpoint(t, reloadedEndpoints, first.EndpointUID, true, nil)
	checkPersistedSubscriptionEndpoint(t, reloadedEndpoints, second.EndpointUID, true, nil)
	checkPersistedSubscriptionEndpoint(t, reloadedEndpoints, divergent.EndpointUID, true, []string{"preview", "stable", "视觉"})
	checkPersistedSubscriptionEndpoint(t, reloadedEndpoints, unlinked.EndpointUID, false, nil)
}

func checkPersistedSharedCapability(t *testing.T, saved *SubscriptionProfile, divergentEndpointUID string) {
	t.Helper()
	if saved == nil || saved.SharedCapability == nil {
		t.Fatalf("persisted linked subscription missing shared capability: %#v", saved)
	}
	shared := saved.SharedCapability
	if !slices.Equal(shared.ModelList, []string{"stable"}) || !shared.SupportsVision ||
		shared.TotalEndpoints != 3 || shared.ConsistentCount != 2 ||
		!slices.Equal(shared.InconsistentKeys, []string{divergentEndpointUID}) {
		t.Errorf("persisted shared capability = %+v", shared)
	}
}

func checkPersistedSubscriptionEndpoint(t *testing.T, store *ProfileStore, endpointUID string, inherited bool, driftDetails []string) {
	t.Helper()
	saved := store.Get(endpointUID)
	if saved == nil {
		t.Fatalf("endpoint %s was not persisted", endpointUID)
	}
	if saved.InheritedFromSubscription != inherited {
		t.Errorf("endpoint %s inheritance = %t, want %t", endpointUID, saved.InheritedFromSubscription, inherited)
	}
	if len(saved.EndpointInconsistencies) != len(driftDetails) {
		t.Fatalf("endpoint %s drift = %+v, want %d warnings", endpointUID, saved.EndpointInconsistencies, len(driftDetails))
	}
	for index, warning := range saved.EndpointInconsistencies {
		if warning.Dimension != "subscription_drift" || warning.Severity != "warning" ||
			!strings.Contains(warning.Detail, driftDetails[index]) {
			t.Errorf("endpoint %s warning %d = %+v, want subscription drift containing %q",
				endpointUID, index, warning, driftDetails[index])
		}
	}
}
