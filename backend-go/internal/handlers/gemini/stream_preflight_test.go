package gemini

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/handlers/common"
)

func runGeminiPreflightFixture(t *testing.T, upstreamType string, closeAfterFrames bool, frames ...string) error {
	t.Helper()

	var preflightErr error
	// Ready pipe reads and writes run before the virtual clock advances to a timeout.
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		resp := &http.Response{Body: reader}
		resultCh := make(chan error, 1)
		go func() {
			_, _, _, err := preflightGeminiStream(resp, upstreamType, common.StreamPreflightTimeouts{
				FirstContentTimeoutMs: 10,
				InactivityTimeoutMs:   250,
			})
			resultCh <- err
		}()
		for _, frame := range frames {
			if _, err := io.WriteString(writer, "data: "+frame+"\n\n"); err != nil {
				t.Fatalf("write SSE line: %v", err)
			}
		}
		if closeAfterFrames {
			_ = writer.Close()
		}
		select {
		case preflightErr = <-resultCh:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("preflight did not return within 300ms of virtual time")
		}
	})
	return preflightErr
}

// TestPreflightGeminiStream_DataErrorTriggersBlacklist 流内错误对象中的认证
// 错误应在预检阶段被识别为拉黑条件（此前 HTTP 200 + 错误体会原样透传）。
func TestPreflightGeminiStream_DataErrorTriggersBlacklist(t *testing.T) {
	err := runGeminiPreflightFixture(t, "openai", false, `{"error":{"code":401,"message":"Invalid API key provided"}}`)
	var blErr *common.ErrBlacklistKey
	if !errors.As(err, &blErr) {
		t.Fatalf("expected ErrBlacklistKey, got %v", err)
	}
	if blErr.Reason != "authentication_error" {
		t.Fatalf("reason = %q, want authentication_error", blErr.Reason)
	}
}

// TestPreflightGeminiStream_DataErrorNonBlacklistFailsOver 非拉黑类流内错误按
// 空响应语义进入 failover。
func TestPreflightGeminiStream_DataErrorNonBlacklistFailsOver(t *testing.T) {
	err := runGeminiPreflightFixture(t, "openai", false, `{"error":{"code":503,"message":"The model is overloaded","status":"UNAVAILABLE"}}`)
	if !errors.Is(err, common.ErrEmptyStreamResponse) {
		t.Fatalf("expected ErrEmptyStreamResponse, got %v", err)
	}
}

// TestPreflightGeminiStream_EmptyStreamAtEOFTriggersFailover usage-only 流在流结束
// 时仍未出现语义内容：按空响应进入 failover（此前任意非空行都会放行）。
func TestPreflightGeminiStream_EmptyStreamAtEOFTriggersFailover(t *testing.T) {
	err := runGeminiPreflightFixture(t, "gemini", true, `{"candidates":[{"content":{"parts":[{"role":"model"}]},"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":5}}`)
	if !errors.Is(err, common.ErrEmptyStreamResponse) {
		t.Fatalf("expected ErrEmptyStreamResponse, got %v", err)
	}
}

// TestPreflightGeminiStream_ContentStreamStillPasses 正常内容流不受错误检测影响。
func TestPreflightGeminiStream_ContentStreamStillPasses(t *testing.T) {
	err := runGeminiPreflightFixture(t, "gemini", false,
		`{"candidates":[{"content":{"parts":[{"text":"hello world"}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"more content"}]}}]}`)
	if err != nil {
		t.Fatalf("preflight returned unexpected error: %v", err)
	}
}
