package utils

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestUnifiedSessionIdentityPrefersEstablishedIdentifiers(t *testing.T) {
	body := []byte(`{"user":"body-user","user_id":"body-id","metadata":{"user_id":"body-meta"}}`)
	for _, tc := range []struct {
		headers http.Header
		want    string
	}{
		{http.Header{"Conversation_id": {"conversation"}, "Session_id": {"session"}, "X-Claude-Code-Session-Id": {"claude"}}, "conversation"},
		{http.Header{"Session_id": {"session"}, "X-Claude-Code-Session-Id": {"claude"}}, "session"},
		{http.Header{"X-Claude-Code-Session-Id": {"claude"}}, "claude"},
		{http.Header{"X-Gemini-Api-Privileged-User-Id": {"gemini"}}, "body-user"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		for name, values := range tc.headers {
			req.Header.Set(name, values[0])
		}
		ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
		httpbridge.SetRequest(ctx, req)
		if got := ExtractExplicitSessionID(ctx, body); got != tc.want {
			t.Errorf("explicit session = %q; want %q", got, tc.want)
		}
	}
}

func TestStructuredSessionIdentityIgnoresUnsupportedMetadataValues(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"metadata":{"user_id":{"device_id":"device","account_uuid":"uuid","session_id":"session","ignored":"extra"}}}`, "user_device_account_uuid_session_session"},
		{`{"metadata":{"user_id":{"team":"engineering","number":10,"empty":"","organization":"acme"}}}`, "organization_acme_team_engineering"},
		{`{"metadata":{"user_id":"existing"}}`, "existing"},
		{`{"metadata":{"user_id":{"empty":"","integer":1}}}`, ""},
		{`{"metadata":{"user_id":{}}}`, ""},
		{`{"metadata":{"user_id":[]}}`, ""},
		{`{"metadata":{"user_id":null}}`, ""},
		{"{", ""},
	} {
		if got := ExtractExplicitSessionID(nil, []byte(tc.body)); got != tc.want {
			t.Errorf("metadata %q produced %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestAgentContextReportsExactCodexMetadataAndRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{
		`{"client_metadata":{"x-openai-subagent":"tool","x-codex-parent-thread-id":"parent"}}`,
		`{"client_metadata":{"x-codex-parent-thread-id":"parent"}}`,
	} {
		got := ExtractAgentContext(nil, []byte(body))
		if got.AgentRole != "subagent" || got.AgentType != "codex_subagent" || got.Confidence != "exact" || got.ParentThreadID != "parent" {
			t.Fatalf("unexpected Codex metadata: %+v", got)
		}
	}
	if got := ExtractAgentContext(nil, []byte("{")); got.AgentRole != "" || got.Confidence != "" {
		t.Fatalf("invalid body received an agent classification: %+v", got)
	}
}
