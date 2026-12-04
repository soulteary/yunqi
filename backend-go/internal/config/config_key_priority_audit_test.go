package config

import (
	"slices"
	"testing"
)

func TestDeprioritizeAPIKeyPersistsProtocolOrderAndAudit(t *testing.T) {
	manager := newTestConfigManager(t, `{
		"upstream":[{"name":"messages","baseUrl":"https://messages.example.com","apiKeys":["msg-first","msg-second"]}],
		"responsesUpstream":[{"name":"responses","baseUrl":"https://responses.example.com","apiKeys":["resp-first","resp-second"]}],
		"chatUpstream":[{"name":"chat","baseUrl":"https://chat.example.com","apiKeys":["chat-first","chat-second"]}],
		"imagesUpstream":[{"name":"images","baseUrl":"https://images.example.com","apiKeys":["image-first","image-second"]}]
	}`)
	manager.CloseWatcher()

	routes := []struct {
		name string
		key  string
	}{
		{"messages", "msg"},
		{"responses", "resp"},
		{"chat", "chat"},
		{"images", "image"},
	}
	wantOrders := map[string][]string{}
	for _, route := range routes {
		wantOrders[route.name] = []string{route.key + "-first", route.key + "-second"}
	}
	for _, route := range routes {
		audit := ManagementAuditContext{
			OperationID: "reorder-" + route.name,
			ActorID:     "test-operator",
			Action:      "channel.key.deprioritize",
			Resource:    route.name,
		}
		if err := manager.DeprioritizeAPIKeyAudited(audit, route.key+"-first"); err != nil {
			t.Fatalf("deprioritize %s key: %v", route.name, err)
		}
		wantOrders[route.name] = []string{route.key + "-second", route.key + "-first"}
		assertProtocolKeyOrders(t, manager.GetConfig(), wantOrders)
		assertCommittedKeyPriorityAudit(t, manager, audit)
	}

	sequence := manager.ManagementAuditSnapshot().NextSequence
	for _, key := range []string{"image-first", "missing-test-key"} {
		if err := manager.DeprioritizeAPIKey(key); err != nil {
			t.Fatalf("deprioritize unchanged key %q: %v", key, err)
		}
	}
	if got := manager.ManagementAuditSnapshot().NextSequence; got != sequence {
		t.Errorf("no-op calls changed the audit sequence from %d to %d", sequence, got)
	}

	reloaded, err := NewConfigManager(manager.configFile, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	assertProtocolKeyOrders(t, reloaded.GetConfig(), wantOrders)
}

func assertCommittedKeyPriorityAudit(t *testing.T, manager *ConfigManager, audit ManagementAuditContext) {
	t.Helper()
	history := manager.ManagementAuditSnapshot().Events
	if len(history) == 0 {
		t.Fatalf("%s priority update has no audit event", audit.Resource)
	}
	event := history[len(history)-1]
	if event.OperationID != audit.OperationID || event.ActorID != audit.ActorID ||
		event.Action != audit.Action || event.Resource != audit.Resource || event.Outcome != "committed" {
		t.Errorf("%s priority audit = %+v, want a committed event for %+v", audit.Resource, event, audit)
	}
}

func assertProtocolKeyOrders(t *testing.T, config Config, wantOrders map[string][]string) {
	t.Helper()
	channels := map[string][]UpstreamConfig{
		"messages": config.Upstream, "responses": config.ResponsesUpstream,
		"chat": config.ChatUpstream, "images": config.ImagesUpstream,
	}
	for protocol, want := range wantOrders {
		upstreams := channels[protocol]
		if len(upstreams) != 1 {
			t.Errorf("%s upstream count = %d, want 1", protocol, len(upstreams))
			continue
		}
		if got := upstreams[0].APIKeys; !slices.Equal(got, want) {
			t.Errorf("%s key order = %v, want %v", protocol, got, want)
		}
	}
}
