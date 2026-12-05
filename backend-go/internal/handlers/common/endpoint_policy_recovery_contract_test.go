package common

import (
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/warmup"
)

func TestEndpointURLPolicyRecoveryPreservesDiscoveredResults(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	urls := BuildDefaultURLResults([]string{"https://first.example", "https://second.example"})
	cases := []struct {
		name   string
		policy autopilot.EndpointAttemptPolicy
		want   []warmup.URLLatencyResult
	}{
		{
			name: "filter panic leaves all discovered URLs",
			policy: autopilot.EndpointAttemptPolicy{
				FilterURLs: func([]string) []string { panic("filter unavailable") },
			},
			want: urls,
		},
		{
			name: "sort panic preserves the filtered list",
			policy: autopilot.EndpointAttemptPolicy{
				FilterURLs: func(urls []string) []string { return urls[1:] },
				SortURLs: func([]string) ([]string, []autopilot.EndpointCandidate) {
					panic("sort unavailable")
				},
			},
			want: urls[1:],
		},
		{
			name: "sort does not introduce an undiscovered URL",
			policy: autopilot.EndpointAttemptPolicy{
				SortURLs: func(urls []string) ([]string, []autopilot.EndpointCandidate) {
					return []string{urls[1], "https://unlisted.example", urls[0]}, nil
				},
			},
			want: []warmup.URLLatencyResult{urls[1], urls[0]},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := applyPolicyToURLs(&tt.policy, urls, "Messages", c); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("URLs = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestEndpointKeyPolicyRecoversFromBindingAndLegacyCallbacks(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	keys := []string{"sk-first", "sk-second"}
	candidate := autopilot.EndpointCandidate{ConsumptionPolicy: "subscription"}
	policy := &autopilot.EndpointAttemptPolicy{
		FilterKeys: func(string, []string) []string { panic("legacy filter unavailable") },
		SortKeys: func(string, []string) ([]string, []autopilot.EndpointCandidate) {
			panic("legacy sorter unavailable")
		},
	}
	if got := callPolicyFilterKeyBindings(policy, "ch", "https://gateway.example", keys, "Messages", c); !reflect.DeepEqual(got, keys) {
		t.Fatalf("filtered keys = %v, want %v", got, keys)
	}
	if got, candidates := callPolicySortKeyBindings(policy, "ch", "https://gateway.example", keys, "Messages", c); !reflect.DeepEqual(got, keys) || len(candidates) != 0 {
		t.Fatalf("sorted keys or candidates = %v, %+v", got, candidates)
	}
	policy.FilterKeyBindings = func(string, string, []string) []string { panic("binding filter unavailable") }
	policy.SortKeyBindings = func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
		return nil, []autopilot.EndpointCandidate{candidate}
	}
	policy.SortKeyBindingsBaseline = func(string, string, []string) ([]string, []autopilot.EndpointCandidate) {
		panic("baseline unavailable")
	}
	if got := callPolicyFilterKeyBindings(policy, "ch", "https://gateway.example", keys, "Messages", c); !reflect.DeepEqual(got, keys) {
		t.Fatalf("filtered binding keys = %v, want %v", got, keys)
	}
	if got, candidates := callPolicySortKeyBindings(policy, "ch", "https://gateway.example", keys, "Messages", c); !reflect.DeepEqual(got, keys) || len(candidates) != 0 {
		t.Fatalf("sorted binding keys or candidates = %v, %+v", got, candidates)
	}
	if got := callPolicySortKeyBindingsBaseline(policy, "ch", "https://gateway.example", keys, "Messages", c); !reflect.DeepEqual(got, keys) {
		t.Fatalf("baseline keys = %v, want %v", got, keys)
	}
}

func TestRawEndpointSelectionHonorsPinAfterFallbackIsRejected(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	upstream := &config.UpstreamConfig{
		Name: "raw-endpoint", BaseURL: "https://gateway.example",
		APIKeys: []string{"sk-first", "sk-pinned"},
	}
	fallback := func(*config.UpstreamConfig, map[string]bool) (string, error) {
		return "sk-unavailable", errors.New("fallback credential unavailable")
	}
	policy := &autopilot.EndpointAttemptPolicy{}
	selectKey := func(failed map[string]bool) (string, error) {
		_, key, err := selectAttemptAPIKeyFiltered(nil, scheduler.ChannelKindMessages, 0, upstream, "", failed, nil, "model", fallback, policy, "Messages", c, nil, nil, "sk-pinned")
		return key, err
	}
	if got, err := selectKey(nil); err != nil || got != "sk-pinned" {
		t.Fatalf("initial selection = %q, %v, want pinned credential", got, err)
	}
	failed := map[string]bool{"sk-pinned": true}
	if got, err := selectKey(failed); err != nil || got != "sk-first" {
		t.Fatalf("selection after pinned failure = %q, %v, want first credential", got, err)
	}
	failed["sk-first"] = true
	if got, err := selectKey(failed); err == nil || got != "" || !strings.Contains(err.Error(), upstream.Name) {
		t.Fatalf("exhausted selection = %q, %v, want an error identifying %s", got, err, upstream.Name)
	}
}
