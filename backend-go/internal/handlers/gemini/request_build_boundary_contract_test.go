package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiRequestBuilderUsesEffectiveBodyForConvertedProviders(t *testing.T) {
	const before = `{"contents":[{"role":"user","parts":[{"text":"original fixture"}]}]}`
	const effective = `{"contents":[{"role":"user","parts":[{"text":"rewritten fixture"}]}]}`
	for _, tc := range []struct{ service, endpoint, content string }{
		{"claude", "/custom/v1/messages", "messages"},
		{"openai", "/custom/v1/chat/completions", "messages"},
		{"responses", "/custom/v1/responses", "input"},
	} {
		t.Run(tc.service, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
			httpbridge.SetValue(c, "requestBodyBytes", []byte(effective))
			upstream := &config.UpstreamConfig{ServiceType: tc.service, BaseURL: "https://provider.example.test/custom#",
				AuthHeader: "x-api-key", CustomHeaders: map[string]string{"X-Fixture-Trace": "effective-body"}}
			req, err := BuildRequestPreview(c, upstream, "fixture-key", []byte(before), "fixture-model", true)
			require.NoError(t, err)
			defer req.Body.Close()
			assert.Equal(t, tc.endpoint, req.URL.Path)
			assert.Equal(t, "fixture-key", req.Header.Get("X-Api-Key"))
			assert.Equal(t, "effective-body", req.Header.Get("X-Fixture-Trace"))
			var body map[string]json.RawMessage
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			assert.JSONEq(t, `"fixture-model"`, string(body["model"]))
			assert.JSONEq(t, "true", string(body["stream"]))
			assert.Contains(t, string(body[tc.content]), "rewritten fixture")
			assert.NotContains(t, string(body[tc.content]), "original fixture")
		})
	}
}

func TestGeminiRequestBuilderSelectsNativeAuthenticationAndStreamPath(t *testing.T) {
	for _, tc := range []struct{ service, override, wantHeader, wantValue string }{
		{"gemini", "x-api-key", "X-Api-Key", "fixture-key"},
		{"other", "bearer", "Authorization", "Bearer fixture-key"},
		{"other", "", "X-Goog-Api-Key", "fixture-key"},
	} {
		t.Run(tc.service+"/"+tc.wantHeader, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
			upstream := &config.UpstreamConfig{ServiceType: tc.service, BaseURL: "https://provider.example.test/", AuthHeader: tc.override}
			req, err := BuildRequestPreview(c, upstream, "fixture-key", []byte(geminiProxyGeneration), "fixture-model", true)
			require.NoError(t, err)
			defer req.Body.Close()
			assert.Equal(t, "/v1beta/models/fixture-model:streamGenerateContent", req.URL.Path)
			assert.Equal(t, "sse", req.URL.Query().Get("alt"))
			assert.Equal(t, tc.wantValue, req.Header.Get(tc.wantHeader))
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, geminiProxyGeneration, string(body))
		})
	}
}

func TestGeminiRequestBuilderRejectsUnapprovedModelsAndUnmatchedToolResults(t *testing.T) {
	const unmatched = `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fixture-tool","response":{"output":"fixture"}}}]}]}`
	for _, tc := range []struct {
		name, service, body, wantError string
		catalog                        bool
	}{
		{"unapproved model", "openai", geminiProxyGeneration, "outside the approved import catalog", true},
		{"malformed preview", "gemini", `{"contents":`, "unexpected end", false},
		{"Claude unmatched tool", "claude", unmatched, "no matching call", false},
		{"OpenAI unmatched tool", "openai", unmatched, "no matching call", false},
		{"Responses unmatched tool", "responses", unmatched, "no matching call", false},
		{"Copilot unmatched tool", "copilot", unmatched, "no matching call", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", nil))
			upstream := &config.UpstreamConfig{ServiceType: tc.service, BaseURL: "https://provider.example.test"}
			if tc.catalog {
				upstream.ModelImport = &config.ModelImportState{Policy: config.ModelImportPolicy{Enabled: true}}
			}
			req, err := BuildRequestPreview(c, upstream, "fixture-key", []byte(tc.body), "fixture-model", false)
			require.ErrorContains(t, err, tc.wantError)
			assert.Nil(t, req)
		})
	}
}

func TestGeminiNativeRequestRewritePreservesPartialShapesAndNumberPrecision(t *testing.T) {
	const raw = `{"contents":[null,{"parts":false},{"parts":[false,{"thoughtSignature":"fixture signature",` +
		`"functionCall":{"name":"lookup","thought_signature":"nested fixture","args":{"nonce":9007199254740993}}}]}],"extension":"preserved"}`
	const expected = `{"contents":[null,{"parts":false},{"parts":[false,{` +
		`"functionCall":{"name":"lookup","args":{"nonce":9007199254740993}}}]}],"extension":"preserved"}`
	upstream := &config.UpstreamConfig{StripThoughtSignature: true}
	got, err := transformGeminiPassthroughBody([]byte(raw), upstream)
	require.NoError(t, err)
	assert.JSONEq(t, expected, string(got))
	assert.Contains(t, string(got), `"nonce":9007199254740993`)
	const noContents = `{ "fixture": {"enabled":true} }`
	got, err = transformGeminiPassthroughBody([]byte(noContents), upstream)
	require.NoError(t, err)
	assert.JSONEq(t, noContents, string(got))
}

func TestGeminiRequestBuilderReturnsNativeRewriteAndURLFailures(t *testing.T) {
	for _, tc := range []struct{ service, base, body, wantError string }{
		{"gemini", "https://provider.example.test", `{"contents":`, "unexpected EOF"},
		{"other", "https://provider.example.test", `{"contents":`, "unexpected EOF"},
		{"gemini", "://provider.example.test", geminiProxyGeneration, "missing protocol scheme"},
	} {
		t.Run(tc.service+" "+tc.wantError, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", strings.NewReader(tc.body)))
			upstream := &config.UpstreamConfig{ServiceType: tc.service, StripThoughtSignature: true}
			req, err := buildProviderRequest(c, upstream, tc.base, "fixture-key", []byte(tc.body), &types.GeminiRequest{}, "fixture-model", false)
			require.ErrorContains(t, err, tc.wantError)
			assert.Nil(t, req)
		})
	}
}
