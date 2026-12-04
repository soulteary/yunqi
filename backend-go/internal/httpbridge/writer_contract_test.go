package httpbridge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func TestHTTPBridgeWriterCommitsStatusWithoutOptionalTransportInterfaces(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	recorder := httptest.NewRecorder()
	plain := struct{ http.ResponseWriter }{recorder}
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(parent)
	ctx, app := NewContext(plain, req)
	defer app.ReleaseCtx(ctx)
	w := Writer(ctx)
	require.Nil(t, w.Pusher())

	_, _, err := w.Hijack()
	require.ErrorIs(t, err, http.ErrNotSupported)
	calls := 0
	SetWriteObserver(ctx, func() func() {
		return func() { calls++ }
	})
	Header(ctx, "X-Temporary", "before-commit")
	Header(ctx, "X-Temporary", "")
	Header(ctx, "X-Final", "committed")
	Status(ctx, http.StatusAccepted)
	require.False(t, w.Written())
	w.Flush()
	require.True(t, w.Written())
	require.Zero(t, w.Size())
	require.Equal(t, http.StatusAccepted, recorder.Code)
	require.Empty(t, recorder.Header().Get("X-Temporary"))
	require.Equal(t, "committed", recorder.Header().Get("X-Final"))
	Status(ctx, http.StatusBadGateway)
	written, err := w.WriteString("body")
	require.NoError(t, err)
	require.Equal(t, 4, written)
	require.Equal(t, 4, w.Size())
	require.Equal(t, http.StatusAccepted, w.Status())
	require.Equal(t, "body", recorder.Body.String())
	require.Equal(t, 2, calls)

	closed := w.CloseNotify()
	cancel()
	select {
	case notified := <-closed:
		require.True(t, notified)
	case <-time.After(time.Second):
		t.Fatal("request cancellation did not reach CloseNotify")
	}
}

func TestHTTPBridgeRequestAndEncodingErrorsPreserveHTTPContract(t *testing.T) {
	app := NewApp()
	app.Post("/items", func(c fiber.Ctx) error {
		var payload map[string]string
		if err := BindJSON(c, &payload); err != nil {
			if errors.Is(err, io.EOF) {
				AbortWithStatus(c, http.StatusLengthRequired)
				return nil
			}
			JSON(c, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return nil
		}
		JSON(c, http.StatusCreated, map[string]any{"unencodable": func() {}})
		return nil
	})
	handler := Handler(app)
	for _, tc := range []struct {
		name string
		body string
		code int
		want string
	}{
		{"empty", "", http.StatusLengthRequired, ""},
		{"invalid", "{", http.StatusBadRequest, `{"error":"invalid request body"}`},
		{"encoding error", `{"name":"fixture"}`, http.StatusInternalServerError, "Internal Server Error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/items", strings.NewReader(tc.body)))
			require.Equal(t, tc.code, recorder.Code, recorder.Body.String())
			require.Equal(t, tc.want, recorder.Body.String())
		})
	}
}

func TestHTTPBridgeClientAddressUsesACompleteValidForwardingList(t *testing.T) {
	for _, tc := range []struct {
		name, forwarded, real, remote, want string
	}{
		{"forwarded IPv6", " 2001:db8::2 , 192.0.2.2", "192.0.2.3", "192.0.2.4:443", "2001:db8::2"},
		{"invalid list uses real IP", "198.51.100.2, invalid", " 192.0.2.3 ", "192.0.2.4:443", "192.0.2.3"},
		{"direct remote endpoint", "", "", "[2001:db8::5]:443", "2001:db8::5"},
		{"bare remote IP", "", "", "192.0.2.4", "192.0.2.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-Forwarded-For", tc.forwarded)
			req.Header.Set("X-Real-IP", tc.real)
			req.RemoteAddr = tc.remote
			ctx, app := NewContext(httptest.NewRecorder(), req)
			defer app.ReleaseCtx(ctx)
			require.Equal(t, tc.want, ClientIP(ctx))
		})
	}
}

func TestHTTPBridgeFallbackSanitizesErrorsAndPreservesCommittedWrites(t *testing.T) {
	app := NewApp()
	app.Post("/method", func(fiber.Ctx) error { return fiber.ErrMethodNotAllowed })
	app.Post("/committed", func(ctx fiber.Ctx) error {
		Text(ctx, http.StatusAccepted, "accepted")
		return errors.New("synthetic backend diagnostic")
	})
	app.Post("/uncommitted", func(fiber.Ctx) error { return errors.New("synthetic backend diagnostic") })
	handler := Handler(app)
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/method", http.StatusNotFound, "404 page not found"},
		{"/committed", http.StatusAccepted, "accepted"},
		{"/uncommitted", http.StatusInternalServerError, "Internal Server Error"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, tc.path, nil))
			require.Equal(t, tc.code, recorder.Code)
			require.Equal(t, tc.body, recorder.Body.String())
		})
	}
}
