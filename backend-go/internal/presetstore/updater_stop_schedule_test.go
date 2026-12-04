package presetstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPresetUpdaterDoesNotReportAnotherCheckAfterStop(t *testing.T) {
	requestStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requestStarted)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	updater := NewPresetUpdater(NewPresetStore(validBundle()), UpdaterConfig{
		Enabled: true, IndexURL: server.URL, AllowInsecureForTesting: true, Interval: time.Minute,
	})
	updater.Start(ctx)
	t.Cleanup(updater.Stop)
	select {
	case <-requestStarted:
	case <-ctx.Done():
		t.Fatal("scheduled preset request did not start")
	}
	updater.Stop()
	if status := updater.Status(); status.Running || status.Checking || status.NextCheckAt != nil {
		t.Fatalf("stopped updater still reports a scheduled check: %+v", status)
	}
}
