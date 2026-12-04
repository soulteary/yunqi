package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestGzipMiddlewareCompressesOptedInStaticResources(t *testing.T) {
	cases := []struct {
		name, path, acceptEncoding string
		compressed                 bool
	}{
		{"bundled asset", "/assets/package.js", "br, gzip", true},
		{"index page", "/index.html", "gzip", true},
		{"static fallback by extension", "/themes/light.css", "gzip", true},
		{"plain response when gzip is unavailable", "/assets/package.js", "br", false},
		{"API response", "/api/channels", "gzip", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const payload = "The first part of the resource. The second part follows."
			app := httpbridge.NewApp()
			app.Use(GzipMiddleware())
			app.Get(tc.path, writeGzipFixture(payload))
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.Header.Set("Accept-Encoding", tc.acceptEncoding)
			recorder := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(recorder, request)
			if !recorder.Flushed {
				t.Error("writer flush did not reach the underlying recorder")
			}
			result := recorder.Result()
			defer result.Body.Close()
			assertGzipFixtureResponse(t, result, tc.compressed, payload)
		})
	}
}

func writeGzipFixture(payload string) fiber.Handler {
	return func(c fiber.Ctx) error {
		writer := httpbridge.Writer(c)
		writer.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		writer.Header().Add("Vary", "Origin")
		first, second := payload[:16], payload[16:]
		if _, err := writer.WriteString(first); err != nil {
			return err
		}
		writer.Flush()
		_, err := writer.Write([]byte(second))
		return err
	}
}

func assertGzipFixtureResponse(t *testing.T, result *http.Response, compressed bool, payload string) {
	t.Helper()
	if result.StatusCode != http.StatusOK {
		t.Fatalf("response status = %d, want 200", result.StatusCode)
	}
	vary := result.Header.Values("Vary")
	if !slices.Contains(vary, "Origin") || slices.Contains(vary, "Accept-Encoding") != compressed {
		t.Errorf("Vary = %v for compressed=%t", vary, compressed)
	}

	var body io.Reader = result.Body
	encoding := result.Header.Get("Content-Encoding")
	if compressed {
		if encoding != "gzip" || result.Header.Get("Content-Length") != "" {
			t.Errorf("compressed response headers = %v", result.Header)
		}
		reader, err := gzip.NewReader(result.Body)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		body = reader
	} else if encoding != "" || result.ContentLength != int64(len(payload)) {
		t.Errorf("uncompressed response headers = %v", result.Header)
	}
	data, err := io.ReadAll(body)
	if err != nil || string(data) != payload {
		t.Errorf("response body = %q, err=%v, want %q", data, err, payload)
	}
}
