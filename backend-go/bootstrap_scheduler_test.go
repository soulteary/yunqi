package main

import (
	"context"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/soulteary/yunqi/internal/handlers"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/presetstore"
	"github.com/soulteary/yunqi/internal/scheduler"
)

func TestSchedulerBootstrapRecordsTheSelectedChannel(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	app.initScheduler()
	app.configureSchedulerPolicies()
	app.configureModelRouting()
	t.Cleanup(func() {
		common.SetRoutingOutcomeRecorderHook(nil)
		common.SetAttemptRecorderHook(nil)
		common.SetSchedulerDecisionHook(nil)
		common.SetScenarioConfigProvider(nil)
		common.SetEndpointPolicyProviderHook(nil)
		common.SetNotifyEndpointResultHook(nil)
		common.SetUsagePatternRecorderHook(nil)
	})

	const requestedModel = "claude-sonnet-4-6"
	upstream := config.UpstreamConfig{
		ChannelUID:      "scheduler-bootstrap-fixture",
		BaseURL:         "http://127.0.0.1:1",
		ServiceType:     "claude",
		APIKeys:         []string{"fixture-upstream"},
		SupportedModels: []string{requestedModel},
	}
	if err := app.cfgManager.AddUpstream(upstream); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"scheduler supplies the profile", t.Context()},
		{"request supplies the profile", autopilot.ContextWithRequestProfile(t.Context(), autopilot.BuildRequestProfile(autopilot.RequestProfileFeatures{
			Model: "initial-model", ChannelKind: "chat", Operation: "completion", EstTokens: 128,
		}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := app.channelScheduler.SelectChannelWithOptions(tc.ctx, scheduler.SelectionOptions{
				Kind: scheduler.ChannelKindMessages, Model: requestedModel,
			})
			if err != nil {
				t.Fatal(err)
			}
			if selected.Upstream == nil || selected.Upstream.ChannelUID != upstream.ChannelUID || selected.AutopilotTraceUID == "" {
				t.Fatalf("selection = %+v", selected)
			}
			traces := app.autopilotManager.SmartRouter().TraceStore().ListRecent(1)
			if len(traces) != 1 {
				t.Fatalf("recorded %d traces, want 1", len(traces))
			}
			trace := traces[0]
			if trace.TraceUID != selected.AutopilotTraceUID || trace.ActualChannelUID != upstream.ChannelUID ||
				trace.RequestedModel != requestedModel || trace.RequestKind != "messages" {
				t.Fatalf("trace = %+v, selected channel = %s", trace, selected.Upstream.ChannelUID)
			}
		})
	}
}

func TestSchedulerBootstrapRecordsConfigurationEvents(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	app.autopilotDB = app.autopilotManager.ProfileStore().DB()
	app.configureEventBus()
	t.Cleanup(func() {
		presetstore.Default().SetEventBus(nil)
		handlers.SetCapabilityTestEventBus(nil)
	})
	store := app.autopilotManager.StateEventStore()
	if store == nil || app.autopilotManager.EventBus() != app.stateEventBus {
		t.Fatal("event bus and persistent feed were not connected")
	}

	events, unsubscribe := app.stateEventBus.Subscribe(eventbus.TypeLogicalChannelRebuilt)
	defer unsubscribe()
	app.cfgManager.RebuildLogicalChannelsAndPublish()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var event eventbus.Event
	select {
	case event = <-events:
		if event.UID == "" || event.Scope != eventbus.ScopeConfig || event.Payload["logicalChannelCount"] != 0 {
			t.Fatalf("configuration event = %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("configuration event was not published")
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, persisted := range store.ListRecent(20) {
			if persisted.UID == event.UID {
				if persisted.Type != event.Type || persisted.Subject != event.Subject {
					t.Fatalf("persisted event = %+v, published event = %+v", persisted, event)
				}
				return
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("configuration event was not persisted")
		}
	}
}
