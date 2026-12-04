package utils

import (
	"net/url"
	"slices"
	"testing"
)

func TestBaseURLMetricsIdentityPreservesRoutingSemantics(t *testing.T) {
	const base = "https://provider.example"
	cases := []struct {
		name, rawURL, service string
		identity              string
		variants              []string
	}{
		{
			name: "explicit default version matches inferred version", rawURL: "  " + base + "/v1/// ", service: "responses",
			identity: base + "/v1", variants: []string{base, base + "/", base + "/v1", base + "/v1/"},
		},
		{
			name: "nondefault version stays a separate identity", rawURL: base + "/labs/v2/", service: "openai",
			identity: base + "/labs/v2", variants: []string{base + "/labs/v2", base + "/labs/v2/"},
		},
		{
			name: "verbatim suffix stays a separate identity", rawURL: base + "/gateway/#", service: "gemini",
			identity: base + "/gateway#", variants: []string{base + "/gateway#", base + "/gateway/#"},
		},
		{
			name: "provider without a default version", rawURL: base + "/organization/", service: "copilot",
			identity: base + "/organization", variants: []string{base + "/organization", base + "/organization/"},
		},
		{
			name: "Gemini version inferred from service", rawURL: base + "/generate", service: "GEMINI",
			identity: base + "/generate/v1beta",
			variants: []string{base + "/generate", base + "/generate/", base + "/generate/v1beta", base + "/generate/v1beta/"},
		},
		{name: "empty base URL", rawURL: " 	 ", service: "chat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MetricsIdentityBaseURL(tc.rawURL, tc.service); got != tc.identity {
				t.Errorf("metrics identity = %q, want %q", got, tc.identity)
			}
			if got := EquivalentBaseURLVariants(tc.rawURL, tc.service); !slices.Equal(got, tc.variants) {
				t.Errorf("lookup variants = %v, want %v", got, tc.variants)
			}
		})
	}
}

func TestRedactURLCredentialsMasksPasswordAndKeepsURLDetails(t *testing.T) {
	const withCredentials = "https://fixture-user:test-password@provider.example:8443/gateway?format=json"
	result, err := url.Parse(RedactURLCredentials(withCredentials))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := result.User.Password()
	if password != "***" || result.User.Username() != "fixture-user" ||
		result.Host != "provider.example:8443" || result.RequestURI() != "/gateway?format=json" {
		t.Errorf("redacted URL = %q, want masked password with the same target", result)
	}
}

func TestRedactURLCredentialsHandlesMissingAndMalformedUserInfo(t *testing.T) {
	cases := []struct{ input, want string }{
		{"", ""},
		{"https://provider.example/gateway", "https://provider.example/gateway"},
		{"https://fixture-user:test-password@bad host/path", "https://fixture-user:***@bad host/path"},
	}
	for _, tc := range cases {
		if got := RedactURLCredentials(tc.input); got != tc.want {
			t.Errorf("redacted URL = %q, want %q", got, tc.want)
		}
	}
}
