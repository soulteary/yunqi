package autopilot

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
)

func TestProtocolDiscoveryReusesClaimedSharedCapability(t *testing.T) {
	const baseURL = "https://provider.example.test"
	store := newTestProfileStore(t)
	runner := NewAutoDiscoveryRunner(store, nil)
	t.Cleanup(runner.Stop)
	runner.client = &http.Client{Transport: modelImportRoundTrip(func(req *http.Request) (*http.Response, error) {
		t.Errorf("reused capability sent a probe to %s", req.URL)
		return nil, errors.New("unexpected probe")
	})}
	channel := &config.UpstreamConfig{ChannelUID: "consumer", ServiceType: "responses"}
	capabilityUID := runner.capabilityUIDForEndpoint(channel, baseURL)
	if capabilityUID == "" || !runner.capabilityProbeLedger.ClaimProbe(capabilityUID) {
		t.Fatal("fixture did not claim the shared capability")
	}
	profile := newTestProfile("profile", "source", "responses", baseURL)
	profile.CapabilityUID = capabilityUID
	profile.AvailableModels = []string{"second", "first", "second"}
	profile.ProtocolModels = map[string][]string{"responses": {"first", "second"}}
	if err := store.Upsert(profile); err != nil {
		t.Fatal(err)
	}
	result := EndpointDiscoveryResult{
		ProtocolOk: true,
		Models:     []string{"current"},
		ProtocolModels: map[string][]string{
			"chat": {"known-chat"},
		},
		ProtocolDiscoveryError: map[string]string{"responses": "obsolete"},
	}
	before := time.Now()
	runner.discoverEndpointProtocols(t.Context(), channel, baseURL, "fixture-key", &result, nil)
	if got := result.ProtocolModels["responses"]; !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("reused models = %v", got)
	}
	if result.ProtocolDiscoverySource["responses"] != "capability_ledger_reuse" ||
		result.ProtocolDiscoveredAt["responses"].Before(before) ||
		!strings.Contains(result.ProtocolDiscoveryMessage["responses"], capabilityUID) {
		t.Fatalf("reused model provenance = %+v", result)
	}
	if result.ProtocolDiscoveryError["responses"] != "" ||
		result.ProtocolDiscoveryError["chat"] != "" ||
		!slices.Equal(result.ProtocolModels["chat"], []string{"known-chat"}) ||
		result.ProtocolDiscoveryError["messages"] == "" {
		t.Fatalf("unexpected peer protocol state: %+v", result)
	}
}

func TestModelDiscoverySeparatesHTTPRejectionFromTransportFailure(t *testing.T) {
	channel := &config.UpstreamConfig{ServiceType: "chat"}
	runner := NewAutoDiscoveryRunner(nil, nil)
	t.Cleanup(runner.Stop)
	const baseURL = "https://provider.example.test"
	const maxReportedDetail = 1024
	client := &http.Client{Transport: modelImportRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/models" || req.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected model list request: %s, authorization %q", req.URL, req.Header.Get("Authorization"))
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", maxReportedDetail) + "excluded tail")),
		}, nil
	})}
	rejected := runner.probeEndpoint(t.Context(), client, channel, baseURL, "fixture-key")
	want := "HTTP 403: " + strings.Repeat("x", maxReportedDetail)
	if rejected.ProtocolOk || rejected.ErrorMessage != want {
		t.Fatalf("rejected endpoint = %+v", rejected)
	}

	transportErr := errors.New("fixture connection closed")
	client.Transport = modelImportRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, transportErr
	})
	unreachable := runner.probeEndpoint(t.Context(), client, channel, baseURL, "fixture-key")
	if unreachable.ProtocolOk || !strings.Contains(unreachable.ErrorMessage, transportErr.Error()) {
		t.Fatalf("transport failure = %+v", unreachable)
	}
	unconfigured := runner.probeEndpoint(t.Context(), client, nil, baseURL, "fixture-key")
	if unconfigured.ProtocolOk || unconfigured.ErrorMessage == "" {
		t.Fatalf("nil channel = %+v", unconfigured)
	}
}
