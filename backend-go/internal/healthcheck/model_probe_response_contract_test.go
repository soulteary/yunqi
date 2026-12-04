package healthcheck

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
)

func TestModelProbeParsesOpenAIAndGeminiCatalogShapes(t *testing.T) {
	body := []byte(`{
		"data":[{"id":"chat-current"},{"id":" "},{"id":"chat-previous"}],
		"models":[{"name":"models/gemini-new"},{"name":"projects/example/models/gemini-stable"},{"name":"plain"},{"name":"models/"}]
	}`)
	want := []string{"chat-current", "chat-previous", "gemini-new", "gemini-stable", "plain"}
	if got := extractModelIDs(body); !slices.Equal(got, want) {
		t.Fatalf("model IDs = %v, want %v", got, want)
	}
	if got := extractModelIDs([]byte(`{"models":"invalid"}`)); got != nil {
		t.Fatalf("invalid catalog produced models %v", got)
	}
}

func TestModelProbeReportsBoundedResponseDetail(t *testing.T) {
	upstreamErr := errors.New("connection closed")
	if got := summarizeDetail(0, []byte("ignored body"), upstreamErr); got != upstreamErr.Error() {
		t.Fatalf("connection error detail = %q", got)
	}
	if got := summarizeDetail(http.StatusUnauthorized, nil, nil); !strings.Contains(got, "401") {
		t.Fatalf("empty authentication failure = %q", got)
	}
}

func TestSparseProbeSelectionKeepsSupportedFailedModelAndIgnoresBlankIDs(t *testing.T) {
	now := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	manager := NewManager(func() config.Config { return config.Config{} }, newFakeKeyHealthStore(), nil, nil, Options{})
	route := &config.UpstreamConfig{SupportedModels: []string{"allowed", "recent-failure"}}
	policy := config.ResolvedHealthCheckPolicy{SparseL2MaxModels: 2, L2ModelQuietPeriod: time.Hour}
	previous := map[string]metrics.KeyHealthRecord{
		"recent-failure": {LastStatus: StatusAuthFailed, LastCheckAt: now.Add(-time.Minute)},
	}
	got := manager.selectL2ProbeModels("fixture", "masked-fixture", route,
		[]string{" ", "unapproved", "allowed", "recent-failure"}, nil, previous, policy, now)
	if !slices.Equal(got, []string{"recent-failure", "allowed"}) {
		t.Fatalf("selected models = %v", got)
	}
	if got := manager.selectL2ProbeModels("fixture", "masked-fixture", route, nil, nil, nil, policy, now); len(got) != 0 {
		t.Fatalf("empty catalog selected models %v", got)
	}
}
