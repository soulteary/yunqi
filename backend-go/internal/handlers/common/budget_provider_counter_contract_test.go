package common

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBudgetProviderCountersDeriveGeminiOutputAndKeepVectorsInputOnly(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, body string
		input, output, cache int
	}{
		{
			name: "Gemini derives missing output from total", protocol: "gemini",
			body:  `{"usageMetadata":{"promptTokenCount":10,"totalTokenCount":19,"thoughtsTokenCount":4,"cachedContentTokenCount":3}}`,
			input: 7, output: 5, cache: 3,
		},
		{
			name: "vectors report input and no output", protocol: "vectors",
			body:  `{"usage":{"prompt_tokens":12,"prompt_tokens_details":{"cached_tokens":2}}}`,
			input: 10, cache: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &usageCapture{ReadCloser: io.NopCloser(strings.NewReader(tc.body))}
			_, err := io.Copy(io.Discard, capture)
			require.NoError(t, err)
			usage, complete := capture.billingUsage(tc.protocol)
			require.True(t, complete)
			require.NotNil(t, usage)
			assert.Equal(t, tc.input, usage.InputTokens)
			assert.Equal(t, tc.output, usage.OutputTokens)
			assert.Equal(t, tc.cache, usage.CacheReadInputTokens)
			assert.Equal(t, tc.input+tc.cache, usage.PromptTokensTotal)
		})
	}
}

func TestBudgetProviderCountersRejectInvalidTotalsAndAliases(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, body string
	}{
		{
			name: "Gemini total below input", protocol: "gemini",
			body: `{"usageMetadata":{"promptTokenCount":10,"totalTokenCount":9}}`,
		},
		{
			name: "Gemini thoughts exceed remaining total", protocol: "gemini",
			body: `{"usageMetadata":{"promptTokenCount":10,"totalTokenCount":12,"thoughtsTokenCount":3}}`,
		},
		{
			name: "Gemini malformed output cannot be inferred", protocol: "gemini",
			body: `{"usageMetadata":{"promptTokenCount":10,"totalTokenCount":12,"candidatesTokenCount":"2"}}`,
		},
		{
			name: "conflicting input aliases", protocol: "responses",
			body: `{"usage":{"input_tokens":8,"prompt_tokens":9,"output_tokens":2}}`,
		},
		{
			name: "mixed protocol cache creation", protocol: "chat",
			body: `{"usage":{"prompt_tokens":10,"completion_tokens":2,"cache_creation_input_tokens":3}}`,
		},
		{
			name: "invalid native cache duration counter", protocol: "messages",
			body: `{"usage":{"input_tokens":10,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":-1}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &usageCapture{ReadCloser: io.NopCloser(strings.NewReader(tc.body))}
			_, err := io.Copy(io.Discard, capture)
			require.NoError(t, err)
			usage, complete := capture.billingUsage(tc.protocol)
			assert.False(t, complete)
			assert.Nil(t, usage)
		})
	}
}
