package providers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestClaudeSystemRoleMovesToTopLevelWithoutLosingCacheBoundaries(t *testing.T) {
	const request = `{
		"model":"summary-model",
		"system":[{"type":"text","text":"Original context","cache_control":{"type":"ephemeral","ttl":"5m"}}],
		"messages":[
			{"role":"user","content":"Read the summary."},
			{"role":"system","content":"  Inline instruction  "},
			{"role":"system","content":["unrecognized",{"type":"text","text":" "},{"type":"text","text":"Cached instruction","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
			{"role":"system","content":" "},
			{"role":"system","content":{"unexpected":true}},
			"legacy-message"
		],
		"fixture_number":9007199254740993
	}`
	got, changed := NormalizeSystemRoleToTopLevelWithChanged([]byte(request))
	if !changed {
		t.Fatal("inline system roles were not moved")
	}
	var wire struct {
		System []struct {
			Text  string `json:"text"`
			Cache struct {
				TTL string `json:"ttl"`
			} `json:"cache_control"`
		} `json:"system"`
		Messages []json.RawMessage `json:"messages"`
		Number   json.Number       `json:"fixture_number"`
	}
	if err := json.Unmarshal(got, &wire); err != nil {
		t.Fatalf("decode normalized Claude request: %v", err)
	}
	var texts, ttls []string
	for _, block := range wire.System {
		texts = append(texts, block.Text)
		ttls = append(ttls, block.Cache.TTL)
	}
	if !slices.Equal(texts, []string{"Original context", "Inline instruction", "Cached instruction"}) ||
		!slices.Equal(ttls, []string{"5m", "", "1h"}) {
		t.Fatalf("system context or cache boundaries changed: texts=%v, lifetimes=%v", texts, ttls)
	}
	if len(wire.Messages) != 2 || !strings.Contains(string(wire.Messages[0]), `"role":"user"`) ||
		string(wire.Messages[1]) != `"legacy-message"` || wire.Number.String() != "9007199254740993" {
		t.Fatalf("normalization changed unrelated request fields: %s", got)
	}
}

func TestClaudeSystemRoleNormalizationRetainsAlreadyNativeRequests(t *testing.T) {
	for _, request := range []string{"{", `{"model":"fixture","system":"top-level"}`, `{ "messages": [{"role":"user","content":"hello"}] }`} {
		data := []byte(request)
		if got, changed := NormalizeSystemRoleToTopLevelWithChanged(data); changed || !bytes.Equal(got, data) {
			t.Fatalf("already-native or invalid request was reserialized: %q → %q (changed=%t)", request, got, changed)
		}
	}
	const native = `{"system":"Original context","messages":[{"role":"system","content":"Additional context"}]}`
	if got := NormalizeSystemRoleToTopLevel([]byte(native)); !bytes.Contains(got, []byte(`"system":[`)) ||
		!bytes.Contains(got, []byte("Additional context")) {
		t.Fatalf("string-valued context was not converted to blocks: %s", got)
	}
}

func TestClaudeBetaHeaderFilteringRetainsSupportedTokensInOrder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		enabled  bool
		rejected []string
		want     []string
	}{
		{"disabled", false, nil, []string{"  supported-one, refused-preview, , supported-two  ", "refused-preview", "supported-three"}},
		{"known token", true, []string{"refused-preview", ""}, []string{"supported-one,supported-two", "supported-three"}},
		{"unspecified token", true, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &config.UpstreamConfig{}
			upstream.SetLearnedCompatTrait(config.TraitUnsupportedBetaHeader, tc.enabled)
			upstream.SetLearnedRejectedBetaTokens(tc.rejected)
			header := http.Header{"Anthropic-Beta": {"  supported-one, refused-preview, , supported-two  ", "refused-preview", "supported-three"}}
			stripUnsupportedBetaHeaderTokens(header, upstream)
			if got := header.Values("Anthropic-Beta"); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("remaining beta values = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClaudeProviderBuildsRoutedBodylessRequestWithQueryAndLearnedBetaFilter(t *testing.T) {
	c := newFiberContext(http.MethodGet, "/team/v1/models?limit=2&after=first", nil, t.Context())
	httpbridge.SetParams(c, httpbridge.Params{{Key: "routePrefix", Value: "team"}})
	upstream := &config.UpstreamConfig{
		BaseURL:     "https://fixture.example.invalid/custom#",
		ServiceType: "claude",
		AuthHeader:  "x-api-key",
		CustomHeaders: map[string]string{
			"Anthropic-Beta": "supported-preview, refused-preview",
			"Authorization":  "Bearer replaced-by-provider",
		},
	}
	upstream.SetLearnedCompatTrait(config.TraitUnsupportedBetaHeader, true)
	upstream.SetLearnedRejectedBetaTokens([]string{"refused-preview"})
	request, data, err := (&ClaudeProvider{}).ConvertToProviderRequest(c, upstream, "fixture-credential")
	if err != nil {
		t.Fatal(err)
	}
	if request.Method != http.MethodGet || request.URL.String() != "https://fixture.example.invalid/custom/models?limit=2&after=first" ||
		request.Body != nil || len(data) != 0 {
		t.Fatalf("bodyless routed request = %s %s, Body=%v, transformed=%q", request.Method, request.URL, request.Body, data)
	}
	if request.Header.Get("Anthropic-Beta") != "supported-preview" ||
		request.Header.Get("X-Api-Key") != "fixture-credential" || request.Header.Get("Authorization") != "" {
		t.Fatalf("prepared header did not preserve the intended provider configuration: %v", request.Header)
	}
}
