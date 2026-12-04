package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatProviderRequestHonorsVersionedBaseAndAuthentication(t *testing.T) {
	const body = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}]}`
	for _, tc := range []struct {
		name        string
		service     string
		base        string
		path        string
		content     string
		wantVersion string
	}{
		{"default chat", "", "https://upstream.example.test", "/v1/chat/completions", "messages", ""},
		{"versioned Responses", "responses", "https://upstream.example.test/custom/#", "/custom/responses", "input", ""},
		{"versioned Claude stream bridge", "claude", "https://upstream.example.test/custom/#", "/custom/messages", "messages", "2023-06-01"},
		{"versioned Gemini", "gemini", "https://upstream.example.test/custom/#", "/custom/chat/completions", "messages", ""},
		{"versioned compatibility fallback", "generic", "https://upstream.example.test/custom/#", "/custom/chat/completions", "messages", ""},
		{"unversioned compatibility fallback", "generic", "https://upstream.example.test", "/v1/chat/completions", "messages", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			if tc.service == "claude" {
				common.SetUpstreamStreamBridge(c, true)
			}
			upstream := &config.UpstreamConfig{ServiceType: tc.service, AuthHeader: "x-api-key", StripThoughtSignature: true,
				CustomHeaders: map[string]string{"X-Fixture-Trace": "provider-matrix"}}
			req, err := buildProviderRequest(c, upstream, tc.base, "fixture-key", []byte(body), "fallback-model", false)
			require.NoError(t, err)
			defer req.Body.Close()
			assert.Equal(t, http.MethodPost, req.Method)
			assert.Equal(t, tc.path, req.URL.Path)
			assert.Empty(t, req.URL.Fragment)
			assert.Equal(t, "fixture-key", req.Header.Get("X-Api-Key"))
			assert.Empty(t, req.Header.Get("Authorization"))
			assert.Equal(t, "provider-matrix", req.Header.Get("X-Fixture-Trace"))
			assert.Equal(t, tc.wantVersion, req.Header.Get("anthropic-version"))
			var payload map[string]json.RawMessage
			require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
			assert.JSONEq(t, `"fixture-model"`, string(payload["model"]))
			assert.Contains(t, string(payload[tc.content]), "fixture prompt")
			if tc.service == "claude" {
				assert.JSONEq(t, `true`, string(payload["stream"]))
			}
		})
	}
}

func TestChatProviderRequestRejectsInvalidRewritesAndURLs(t *testing.T) {
	const valid = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}]}`
	for _, tc := range []struct{ service, endpoint, body string }{
		{"openai", "https://upstream.example.test", `{"model":`},
		{"responses", "https://upstream.example.test", `{"model":`},
		{"claude", "https://upstream.example.test", `{"model":`},
		{"copilot", "https://upstream.example.test", `{"model":`},
		{"gemini", "https://upstream.example.test", `{"model":`},
		{"generic", "https://upstream.example.test", `{"model":`},
		{"openai", "://upstream.example.test", valid},
	} {
		t.Run(tc.service+" "+tc.endpoint, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			upstream := &config.UpstreamConfig{ServiceType: tc.service,
				LearnedCompatTraits: map[string]bool{string(config.TraitNormalizeNonstandardChatRoles): true}}
			req, err := buildProviderRequest(c, upstream, tc.endpoint, "fixture-key", []byte(tc.body), "fallback-model", false)
			require.Error(t, err)
			assert.Nil(t, req)
		})
	}
}

func TestChatRequestStripsThinkingAndPreservesOtherContent(t *testing.T) {
	const original = `{"model":"fixture-model","nonce":9007199254740993,"messages":[null,{"role":"user","content":"plain"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"private trace"},` +
		`{"type":"redacted_thinking","data":"private data"},"opaque fixture",{"type":"text","text":"reply"}]}]}`
	const want = `{"model":"fixture-model","nonce":9007199254740993,"messages":[null,{"role":"user","content":"plain"},` +
		`{"role":"assistant","content":["opaque fixture",{"type":"text","text":"reply"}]}]}`
	stripped := stripThinkingBlocksFromBody([]byte(original))
	assert.JSONEq(t, want, string(stripped))
	assert.Contains(t, string(stripped), `"nonce":9007199254740993`)
	for _, unchanged := range []string{`{"model":`, `{ "messages": "fixture" }`, `{ "messages": [{"content":["plain"]}] }`} {
		assert.Equal(t, unchanged, string(stripThinkingBlocksFromBody([]byte(unchanged))))
	}
}
