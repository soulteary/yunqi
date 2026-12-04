package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/redaction"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDiagnosticHTTPReportsCapacityWithPrivateCachePolicy(t *testing.T) {
	registry := NewRegistry()
	ctx, timing := WithTiming(t.Context())
	_, retained := registry.startDiagnostics(ctx, "responses", timing)
	retained.link("fixture-correlation", "fixture-internal-trace")
	retained.Finish(http.StatusBadGateway, false)
	app := httpbridge.NewApp()
	app.Get("/api/diagnostics/:id", registry.ServeDiagnostic)
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		id, responseError string
		status            int
	}{
		{"invalid%20id", "invalid_request_id", http.StatusBadRequest},
		{"missing-fixture", "request_diagnostic_not_retained", http.StatusNotFound},
		{"fixture-correlation", "", http.StatusOK},
		{retained.Snapshot().ID, "", http.StatusOK},
	} {
		t.Run(tc.id, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/diagnostics/"+tc.id, nil))
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
			var response struct {
				Error           string
				Storage         string
				RequestCapacity int
				AttemptCapacity int
				EventCapacity   int
				Request         RequestDiagnostic
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			require.Equal(t, tc.responseError, response.Error)
			if tc.status == http.StatusOK {
				require.Equal(t, "memory", response.Storage)
				require.Equal(t, MaxDiagnosticRequests, response.RequestCapacity)
				require.Equal(t, MaxDiagnosticAttempts, response.AttemptCapacity)
				require.Equal(t, MaxDiagnosticEvents, response.EventCapacity)
				require.Equal(t, retained.Snapshot().ID, response.Request.ID)
				require.True(t, response.Request.Completed)
				require.Equal(t, http.StatusBadGateway, response.Request.StatusCode)
				require.Equal(t, "failed", response.Request.Events[len(response.Request.Events)-1].Outcome)
			}
		})
	}
}

func TestOTLPEnvironmentEndpointPriorityAndValidation(t *testing.T) {
	for _, name := range []string{
		"YUNQI_OTLP_ENABLED", "YUNQI_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_SERVICE_NAME", "YUNQI_OTLP_SAMPLE_RATIO", "YUNQI_OTLP_PROPAGATE_UPSTREAM",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("YUNQI_OTLP_ENABLED", "true")
	config, err := OTLPConfigFromEnv()
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:4318/v1/traces", config.Endpoint)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://telemetry.example.test/")
	config, err = OTLPConfigFromEnv()
	require.NoError(t, err)
	require.Equal(t, "https://telemetry.example.test/v1/traces", config.Endpoint)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://traces.example.test/traces")
	t.Setenv("OTEL_SERVICE_NAME", "gateway-fixture")
	t.Setenv("YUNQI_OTLP_SAMPLE_RATIO", "0.25")
	t.Setenv("YUNQI_OTLP_PROPAGATE_UPSTREAM", "false")
	config, err = OTLPConfigFromEnv()
	require.NoError(t, err)
	require.Equal(t, "https://traces.example.test/traces", config.Endpoint)
	require.Equal(t, "gateway-fixture", config.ServiceName)
	require.Equal(t, 0.25, config.SampleRatio)
	require.False(t, config.PropagateUpstream)

	for _, tc := range []struct{ key, value, message string }{
		{"YUNQI_OTLP_ENABLED", "bad-boolean", "invalid YUNQI_OTLP_ENABLED"},
		{"YUNQI_OTLP_SAMPLE_RATIO", "bad-number", "invalid OTLP sample ratio"},
		{"YUNQI_OTLP_PROPAGATE_UPSTREAM", "bad-boolean", "invalid OTLP propagation flag"},
		{"OTEL_SERVICE_NAME", "invalid\nservice", "invalid OTLP service name"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := OTLPConfigFromEnv()
			require.EqualError(t, err, tc.message)
		})
	}
}

type failedTraceBody struct{ err error }

func (b failedTraceBody) Read([]byte) (int, error) { return 0, b.err }
func (b failedTraceBody) Close() error             { return b.err }

func TestUpstreamTracingFinishesExactlyOnceAcrossTransportFailures(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()
	ctx := context.WithValue(t.Context(), tracingContextKey{}, &Tracing{tracer: provider.Tracer("fixture")})
	t.Run("no request or tracing context", func(t *testing.T) {
		request, finish := StartUpstreamTrace(nil, "responses")
		require.Nil(t, request)
		finish(nil, nil)
		untraced := httptest.NewRequest(http.MethodGet, "/", nil)
		request, finish = StartUpstreamTrace(untraced, "responses")
		require.Same(t, untraced, request)
		finish(nil, nil)
	})

	transportFailure := errors.New("fixture connection failed")
	for _, tc := range []struct {
		name     string
		response *http.Response
		err      error
		status   codes.Code
	}{
		{"missing response", nil, nil, codes.Error},
		{"transport failed", nil, transportFailure, codes.Error},
		{"status error", &http.Response{StatusCode: http.StatusBadGateway}, nil, codes.Error},
		{"no body", &http.Response{StatusCode: http.StatusNoContent}, nil, codes.Unset},
		{"read failed", &http.Response{StatusCode: http.StatusOK, Body: failedTraceBody{err: transportFailure}}, nil, codes.Error},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(exporter.GetSpans())
			request, finish := StartUpstreamTrace((&http.Request{Method: http.MethodGet}).WithContext(ctx), "fixture-protocol")
			require.NotNil(t, request.Header)
			finish(tc.response, tc.err)
			if tc.response != nil && tc.response.Body != nil {
				_, err := io.ReadAll(tc.response.Body)
				require.ErrorIs(t, err, transportFailure)
				require.ErrorIs(t, tc.response.Body.Close(), transportFailure)
			}
			spans := exporter.GetSpans()
			require.Len(t, spans, before+1)
			require.Equal(t, "yunqi.upstream.other", spans[before].Name)
			require.Equal(t, tc.status, spans[before].Status.Code)
		})
	}
}

func TestTelemetryMetricsExposesTracingStateWithPrivateCachePolicy(t *testing.T) {
	restore := redaction.Enable(nil)
	defer restore()
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-probe=fixture%2Fcollector%2Fcredential")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "")
	registry := NewRegistry()

	app := httpbridge.NewApp()
	app.Get("/metrics", registry.Serve)
	handler := httpbridge.Handler(app)
	scrape := func(enabled string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
		require.Equal(t, "text/plain; version=0.0.4; charset=utf-8", recorder.Header().Get("Content-Type"))
		require.Contains(t, recorder.Body.String(), "yunqi_otel_enabled "+enabled+"\n")
	}
	scrape("0")
	settings := OTLPConfig{
		Enabled: true, Endpoint: "http://127.0.0.1:1/v1/traces", ServiceName: "gateway-fixture", SampleRatio: 0,
	}
	require.ErrorContains(t, registry.ConfigureTracing(t.Context(), settings, nil), "HTTP client is required")
	require.NoError(t, registry.ConfigureTracing(t.Context(), settings, &http.Client{}))
	t.Cleanup(func() { require.NoError(t, registry.ShutdownTracing(context.Background())) })
	require.ErrorContains(t, registry.ConfigureTracing(t.Context(), settings, &http.Client{}), "already configured")
	require.Equal(t, redaction.Mask, redaction.String("fixture/collector/credential"))

	scrape("1")
}

func TestTelemetryFirstContentStopsItsPhaseWhileStreamingContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, timing := WithTiming(t.Context())
		before := Phase(ctx, "upstream_first_content")
		time.Sleep(40 * time.Millisecond)
		MarkFirstContent(ctx)
		stream := Phase(ctx, "downstream_write")
		time.Sleep(60 * time.Millisecond)
		before()
		stream()
		timing.Finish()
		MarkFirstContent(ctx)
		snapshot := timing.Snapshot()
		require.EqualValues(t, 40, snapshot.StagesMs["upstream_first_content"])
		require.EqualValues(t, 60, snapshot.StagesMs["downstream_write"])

		registry := NewRegistry()
		_, diagnostic := registry.startDiagnostics(ctx, "responses", timing)
		require.Zero(t, diagnostic.Elapsed(time.Now().Add(-time.Second)))
		time.Sleep(5 * time.Millisecond)
		require.EqualValues(t, 5, diagnostic.Elapsed(time.Now()))
		diagnostic.DropUpdate()
		require.Equal(t, 1, diagnostic.Snapshot().DroppedEvents)
	})
}
