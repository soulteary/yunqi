package providers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiProviderBuildsVersionedRequestsWithTools(t *testing.T) {
	const payload = `{"model":"fixture-model","stream":true,"max_tokens":42,"temperature":0.6,` +
		`"system":[{"type":"text","text":"fixture system"}],"messages":[{"role":"user","content":"fixture question"}],` +
		`"tools":[{"name":"bare","input_schema":null},{"name":"partial","input_schema":{"required":["query"]}},` +
		`{"name":"scalar","input_schema":"invalid fixture schema"}]}`
	const wantBody = `{"contents":[{"role":"user","parts":[{"text":"fixture question"}]}],` +
		`"systemInstruction":{"parts":[{"text":"fixture system"}]},"generationConfig":{"maxOutputTokens":42,"temperature":0.6},` +
		`"tools":[{"functionDeclarations":[{"name":"bare","description":"","parameters":{"type":"object","properties":{}}},` +
		`{"name":"partial","description":"","parameters":{"required":["query"],"type":"object","properties":{}}},` +
		`{"name":"scalar","description":"","parameters":{"type":"object","properties":{}}}]}]}`
	for _, tc := range []struct{ base, path string }{
		{"https://gemini.example.test", "/v1beta/models/fixture-model:streamGenerateContent"},
		{"https://gemini.example.test/custom/v2beta/", "/custom/v2beta/models/fixture-model:streamGenerateContent"},
		{"https://gemini.example.test/custom#", "/custom/models/fixture-model:streamGenerateContent"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			client := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(payload))
			client.Header.Set("Authorization", "Bearer fixture-proxy-key")
			httpbridge.SetRequest(c, client)
			upstream := &config.UpstreamConfig{BaseURL: tc.base, CustomHeaders: map[string]string{"X-Fixture-Trace": "gemini"}}
			req, original, err := (&GeminiProvider{}).ConvertToProviderRequest(c, upstream, "fixture-upstream-key")
			require.NoError(t, err)
			defer req.Body.Close()
			assert.Equal(t, payload, string(original))
			assert.Equal(t, tc.path, req.URL.Path)
			assert.Equal(t, "sse", req.URL.Query().Get("alt"))
			assert.Equal(t, "fixture-upstream-key", req.Header.Get("x-goog-api-key"))
			assert.Equal(t, "gemini", req.Header.Get("X-Fixture-Trace"))
			assert.Empty(t, req.Header.Get("Authorization"))
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.JSONEq(t, wantBody, string(body))
		})
	}
}

func TestGeminiProviderReturnsRequestBuildFailures(t *testing.T) {
	const valid = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture question"}]}`
	for _, tc := range []struct {
		name, base, payload string
		body                io.Reader
	}{
		{"read failure", "https://gemini.example.test", "", iotest.ErrReader(io.ErrUnexpectedEOF)},
		{"invalid payload", "https://gemini.example.test", `{"model":`, strings.NewReader(`{"model":`)},
		{"invalid endpoint", "://gemini.example.test", valid, strings.NewReader(valid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", tc.body))
			req, original, err := (&GeminiProvider{}).ConvertToProviderRequest(c, &config.UpstreamConfig{BaseURL: tc.base}, "fixture-key")
			require.Error(t, err)
			assert.Nil(t, req)
			assert.Equal(t, tc.payload, string(original))
		})
	}
}

func TestGeminiProviderConvertsStopReasonsToolsAndUsage(t *testing.T) {
	const text = `{"text":"fixture answer"}`
	const tool = `{"functionCall":{"name":"lookup","args":{"city":"Paris"}}}`
	for _, tc := range []struct {
		finish, parts, want string
		tool                bool
	}{
		{"STOP", text, "end_turn", false},
		{"STOP", "null," + text + "," + tool, "tool_use", true},
		{"length", text, "max_tokens", false},
	} {
		t.Run(tc.want, func(t *testing.T) {
			body := `{"modelVersion":"fixture-model-v2","candidates":[{"content":{"parts":[` + tc.parts + `]},` +
				`"finishReason":"` + tc.finish + `"}],"usageMetadata":{"promptTokenCount":13,"candidatesTokenCount":5}}`
			got, err := (&GeminiProvider{}).ConvertToClaudeResponse(&types.ProviderResponse{StatusCode: http.StatusOK, Body: []byte(body)})
			require.NoError(t, err)
			assert.Equal(t, "fixture-model-v2", got.Model)
			assert.Equal(t, tc.want, got.StopReason)
			require.NotEmpty(t, got.Content)
			assert.Equal(t, "fixture answer", got.Content[0].Text)
			if tc.tool {
				require.Len(t, got.Content, 2)
				assert.Equal(t, "tool_use", got.Content[1].Type)
				assert.NotEmpty(t, got.Content[1].ID)
				assert.Equal(t, "lookup", got.Content[1].Name)
				assert.Equal(t, map[string]any{"city": "Paris"}, got.Content[1].Input)
			}
			require.NotNil(t, got.Usage)
			assert.Equal(t, 13, got.Usage.InputTokens)
			assert.Equal(t, 5, got.Usage.OutputTokens)
			require.NotNil(t, got.Usage.Provenance)
			assert.Equal(t, "gemini", got.Usage.Provenance.Protocol)
			assert.JSONEq(t, `{"promptTokenCount":13,"candidatesTokenCount":5}`, string(got.Usage.Provenance.RawUsage))
		})
	}
}

func TestGeminiProviderParsesPartialResponseEnvelopes(t *testing.T) {
	for _, body := range []string{`{"modelVersion":"fixture-model"}`, `{"candidates":[null]}`,
		`{"candidates":[{}]}`, `{"candidates":[{"content":{"parts":"not an array"}}]}`} {
		got, err := (&GeminiProvider{}).ConvertToClaudeResponse(&types.ProviderResponse{StatusCode: http.StatusOK, Body: []byte(body)})
		require.NoError(t, err)
		assert.Equal(t, "assistant", got.Role)
		assert.Empty(t, got.Content)
		assert.Nil(t, got.Usage)
	}
	got, err := (&GeminiProvider{}).ConvertToClaudeResponse(&types.ProviderResponse{Body: []byte(`{"candidates":`)})
	var malformed *json.SyntaxError
	require.ErrorAs(t, err, &malformed)
	assert.Nil(t, got)
}
