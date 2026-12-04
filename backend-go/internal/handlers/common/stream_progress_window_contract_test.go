package common

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamProgressLogsWindowAndCumulativeCounts(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "progress.log")
	require.NoError(t, err)
	previous := log.Writer()
	log.SetOutput(output)
	t.Cleanup(func() {
		log.SetOutput(previous)
		_ = output.Close()
	})
	readLog := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(output.Name())
		require.NoError(t, err)
		return string(data)
	}

	synctest.Test(t, func(t *testing.T) {
		progress := NewStreamProgressLogger("Fixture", time.Time{}, true, "[fixture-session]")
		progress.AddText("字")
		progress.AddText(" ")
		progress.AddBytes(2)
		progress.AddBytes(0)
		progress.Tick()
		assert.NotContains(t, readLog(t), "[Fixture-Stream-Progress]")
		time.Sleep(time.Second)
		progress.Tick()
		progress.AddBytes(5)
		progress.Finish("completed")
		logged := readLog(t)
		assert.Equal(t, 2, strings.Count(logged, "[Fixture-Stream-Progress]"))
		assert.Contains(t, logged, "[Fixture-Stream-Progress] [fixture-session] status=progress")
		assert.Contains(t, logged, "windowTokens=3 totalTokens=3 windowChars=4 totalChars=4")
		assert.Contains(t, logged, "[Fixture-Stream-Progress] [fixture-session] status=completed")
		assert.Contains(t, logged, "windowTokens=1 totalTokens=4 windowChars=5 totalChars=9")
	})
}

func TestCanceledStreamProgressFallbackRecordsOneTerminalOutcome(t *testing.T) {
	registry := telemetry.NewRegistry()
	app := httpbridge.NewApp()
	app.Use(registry.Middleware())
	app.Post("/v1/messages", func(c fiber.Ctx) error {
		ctx, cancel := context.WithCancel(httpbridge.Request(c).Context())
		progress := NewStreamProgressLogger("Messages", time.Now(), false).WithMetricsContext(ctx)
		cancel()
		progress.FinishMetricsFallback()
		progress.Finish("completed")
		return nil
	})
	httpbridge.Handler(app).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	var output bytes.Buffer
	registry.WritePrometheus(&output)
	assert.Contains(t, output.String(), `yunqi_sse_terminals_total{endpoint="messages",outcome="canceled"} 1`)
	assert.NotContains(t, output.String(), `outcome="completed"`)
}
