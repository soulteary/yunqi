package common

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestUpstreamLocalRequestBuildFailureLeavesCredentialHealthUntouched(t *testing.T) {
	const endpoint = "https://provider.example.test"
	const model = "fixture-model"
	const firstKey = "fixture-primary"
	expected := errors.New("fixture request cannot be built")
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: "fixture-build", Status: "active", ServiceType: "claude", BaseURL: endpoint,
		APIKeys: []string{firstKey, "fixture-backup"},
	})
	t.Cleanup(cleanup)
	channel := cfg.GetConfig().Upstream[0]
	body := `{"model":"fixture-model","messages":[{"role":"user","content":"Read the note."}]}`
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	var built []string
	handled, key, _, failover, usage, err := TryUpstreamWithAllKeys(
		ctx, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
		BuildDefaultURLResults([]string{endpoint}), []byte(body), nil, false,
		func(up *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(up, failed, "Messages")
		},
		func(_ fiber.Ctx, _ *config.UpstreamConfig, key string) (*http.Request, error) {
			built = append(built, key)
			return nil, expected
		}, nil, nil, nil, unreachableLocalFailureSuccess(t), model, "", 0, nil,
	)
	require.ErrorIs(t, err, expected)
	require.ErrorContains(t, err, "request build failed")
	require.Equal(t, []string{firstKey}, built)
	require.False(t, handled)
	require.Empty(t, key)
	require.Nil(t, failover)
	require.Nil(t, usage)
	require.False(t, httpbridge.Writer(ctx).Written())
	service := scheduler.NormalizedMetricsServiceType(scheduler.ChannelKindMessages, channel.ServiceType)
	require.Equal(t, metrics.CircuitStateClosed, mm.GetKeyCircuitState(endpoint, firstKey, service))
}

func TestUpstreamVisionMismatchStopsBeforeKeySelection(t *testing.T) {
	const endpoint = "https://provider.example.test"
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "text-only fixture", ChannelUID: "fixture-vision", Status: "active", ServiceType: "claude", BaseURL: endpoint,
		APIKeys: []string{"fixture-key"},
	})
	t.Cleanup(cleanup)
	channel := cfg.GetConfig().Upstream[0]
	channel.NoVision = true
	body := `{"model":"fixture-model","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	handled, key, _, failover, usage, err := TryUpstreamWithAllKeys(
		ctx, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
		BuildDefaultURLResults([]string{endpoint}), []byte(body), nil, false,
		func(*config.UpstreamConfig, map[string]bool) (string, error) {
			t.Fatal("selected a credential for an unsupported request")
			return "", nil
		},
		func(fiber.Ctx, *config.UpstreamConfig, string) (*http.Request, error) {
			t.Fatal("built a provider request for an unsupported request")
			return nil, nil
		}, nil, nil, nil, unreachableLocalFailureSuccess(t), "fixture-model", "", 0, nil,
	)
	require.ErrorContains(t, err, "does not support vision")
	require.False(t, handled)
	require.Empty(t, key)
	require.Nil(t, failover)
	require.Nil(t, usage)
	require.False(t, httpbridge.Writer(ctx).Written())
}

func unreachableLocalFailureSuccess(t *testing.T) HandleSuccessFunc {
	t.Helper()
	return func(fiber.Ctx, *http.Response, *config.UpstreamConfig, string, []byte) (*types.Usage, error) {
		t.Fatal("received an unexpected upstream response")
		return nil, nil
	}
}
