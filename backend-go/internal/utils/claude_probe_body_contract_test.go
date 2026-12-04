package utils

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestClaudeProbeBodyPreservesNormalizedSessionAndRequestBytes(t *testing.T) {
	body := encodeProbeFixture(t, map[string]any{
		"system":   []any{NewClaudeCodeProbeBillingBlock(), NewClaudeCodeProbeIdentityBlock(), "retained"},
		"metadata": map[string]string{"user_id": `{"session_id":" existing-session "}`},
		"model":    "fixture-model",
	})
	got, session := EnsureClaudeCodeProbeBody(body)
	if !bytes.Equal(got, body) || session != "existing-session" {
		t.Fatalf("normalized request changed: session=%q body=%s", session, got)
	}
}

func TestClaudeProbeBodyOrdersUniqueIdentityAndKeepsCustomBlocks(t *testing.T) {
	custom := map[string]any{"type": "text", "text": "custom instructions"}
	body := encodeProbeFixture(t, map[string]any{
		"system":   []any{custom, NewClaudeCodeProbeIdentityBlock(), NewClaudeCodeProbeBillingBlock(), NewClaudeCodeProbeIdentityBlock(), NewClaudeCodeProbeBillingBlock(), "raw"},
		"metadata": map[string]string{"user_id": "invalid metadata"},
	})
	got, session := EnsureClaudeCodeProbeBody(body)
	out := decodeProbeFixture(t, got)
	blocks, ok := out["system"].([]any)
	if !ok || len(blocks) != 4 || claudeCodeProbeSystemBlockText(blocks[0]) != ClaudeCodeProbeBillingHeader ||
		claudeCodeProbeSystemBlockText(blocks[1]) != ClaudeCodeProbeIdentity || claudeCodeProbeSystemBlockText(blocks[2]) != custom["text"] || blocks[3] != "raw" {
		t.Fatalf("supplied blocks did not survive normalization in order: %+v", out["system"])
	}
	checkProbeFixtureSession(t, out, session)
}

func TestClaudeProbeStringSystemKeepsExistingTextAndAddsOnlyMissingBlocks(t *testing.T) {
	for _, system := range []string{
		"  ",
		"custom instructions",
		ClaudeCodeProbeBillingHeader + "\ncustom instructions",
		ClaudeCodeProbeIdentity + "\ncustom instructions",
		ClaudeCodeProbeBillingHeader + "\n" + ClaudeCodeProbeIdentity + "\ncustom instructions",
	} {
		got, session := EnsureClaudeCodeProbeBody(encodeProbeFixture(t, map[string]any{"system": system, "metadata": map[string]any{"user_id": 7}}))
		out := decodeProbeFixture(t, got)
		text, ok := out["system"].(string)
		if !ok || strings.Count(text, ClaudeCodeProbeBillingHeader) != 1 || strings.Count(text, ClaudeCodeProbeIdentity) != 1 ||
			(strings.Contains(system, "custom instructions") && !strings.Contains(text, "custom instructions")) {
			t.Fatalf("unexpected system text %q for %q", text, system)
		}
		checkProbeFixtureSession(t, out, session)
	}
}

func TestClaudeProbeBodyHandlesInvalidAndNullJSONWithoutMutation(t *testing.T) {
	for _, body := range [][]byte{[]byte("{"), []byte("null"), []byte("[]")} {
		got, session := EnsureClaudeCodeProbeBody(body)
		if !bytes.Equal(got, body) {
			t.Errorf("invalid input %q changed to %q", body, got)
		}
		if _, err := uuid.Parse(session); err != nil {
			t.Errorf("fallback session %q: %v", session, err)
		}
	}
}

func TestClaudeProbeBodyAddsDefaultSystemWhenMissing(t *testing.T) {
	got, session := EnsureClaudeCodeProbeBody([]byte(`{"model":"fixture-model"}`))
	out := decodeProbeFixture(t, got)
	blocks, ok := out["system"].([]any)
	if !ok || len(blocks) != 2 || claudeCodeProbeSystemBlockText(blocks[0]) != ClaudeCodeProbeBillingHeader ||
		claudeCodeProbeSystemBlockText(blocks[1]) != ClaudeCodeProbeIdentity || out["model"] != "fixture-model" {
		t.Fatalf("default system did not preserve the request: %+v", out)
	}
	checkProbeFixtureSession(t, out, session)
}

func encodeProbeFixture(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodeProbeFixture(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func checkProbeFixtureSession(t *testing.T, payload map[string]any, session string) {
	t.Helper()
	if got := claudeCodeProbeSessionID(payload); got != session {
		t.Fatalf("metadata session %q disagrees with returned %q", got, session)
	}
	if _, err := uuid.Parse(session); err != nil {
		t.Fatalf("generated session %q: %v", session, err)
	}
}
