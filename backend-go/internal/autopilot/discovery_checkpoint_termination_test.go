package autopilot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
)

func TestDiscoveryLeavesTaskResumableOnCanceledRun(t *testing.T) {
	runner, _, store := newRunnerWithTaskStore(t)
	const channelUID = "canceled-discovery"
	channel := &config.UpstreamConfig{
		ChannelUID:  channelUID,
		ServiceType: "chat",
		BaseURL:     "https://provider.example.test",
		APIKeys:     []string{"fixture-key"},
	}
	runner.client = &http.Client{Transport: modelImportRoundTrip(func(req *http.Request) (*http.Response, error) {
		t.Errorf("canceled discovery sent a probe to %s", req.URL)
		return nil, errors.New("unexpected probe")
	})}
	if err := store.Start(channelUID, "", "chat"); err != nil {
		t.Fatal(err)
	}
	task := &DiscoveryTask{ChannelUID: channelUID, Status: DiscoveryStatusRunning}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner.runDiscovery(ctx, task, channel, nil)
	if task.Status != DiscoveryStatusRunning || task.FinishedAt != nil || len(task.Endpoints) != 0 {
		t.Fatalf("canceled discovery = %+v", task)
	}
	running, err := store.LoadRunning()
	if err != nil || len(running) != 1 || running[0].ChannelUID != channelUID {
		t.Fatalf("running checkpoints after cancellation = %+v, %v", running, err)
	}
}

func TestDiscoveryPersistsFailureWhenNoEndpointIsConfigured(t *testing.T) {
	runner, _, store := newRunnerWithTaskStore(t)
	const channelUID = "unconfigured-endpoints"
	if err := store.Start(channelUID, "", "chat"); err != nil {
		t.Fatal(err)
	}
	task := &DiscoveryTask{ChannelUID: channelUID, Status: DiscoveryStatusRunning}
	runner.runDiscovery(t.Context(), task, &config.UpstreamConfig{ChannelUID: channelUID}, nil)
	if task.Status != DiscoveryStatusFailed || task.FinishedAt == nil || !strings.Contains(task.Error, "API Key") {
		t.Fatalf("unconfigured discovery = %+v", task)
	}
	running, err := store.LoadRunning()
	if err != nil || len(running) != 0 {
		t.Fatalf("finished task remains resumable: %+v, %v", running, err)
	}
}
