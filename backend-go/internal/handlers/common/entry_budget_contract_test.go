package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestEntryBudgetRejectsUnpricedOrUnreplayableRequests(t *testing.T) {
	manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "rejections.db"))
	t.Cleanup(func() { _ = manager.Close() })
	policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000_000, RequestCapNanoUSD: 1_000_000_000}
	session, err := manager.Start(context.Background(), policy, "fixture-request")
	require.NoError(t, err)
	defer session.ParentDone()

	price := 1.0
	channel := &config.UpstreamConfig{ModelCapabilities: map[string]config.UpstreamModelCapability{
		"fixture-model": {Pricing: &config.ModelPricing{InputCacheMissPrice: &price, OutputPrice: &price}},
	}}
	for _, tc := range []struct {
		name string
		body string
		path string
		edit func(*http.Request)
	}{
		{name: "invalid JSON", body: `{`},
		{name: "missing model", body: `{"max_tokens":20}`},
		{name: "no model price", body: `{"model":"fixture-unpriced","max_tokens":20}`},
		{name: "multimodal content", body: `{"model":"fixture-model","input":[{"type":"input_image"}],"max_tokens":20}`},
		{name: "unsupported image endpoint", body: `{"model":"fixture-model","max_tokens":20}`, path: "/v1/images/generations"},
		{name: "noninteger limit", body: `{"model":"fixture-model","max_tokens":1.5}`},
		{name: "zero limit", body: `{"model":"fixture-model","max_tokens":0}`},
		{name: "missing output bound", body: `{"model":"fixture-model","input":"hello"}`},
		{name: "oversized body", body: `{"model":"fixture-model","input":"` + strings.Repeat("a", 300) + `","max_tokens":20}`},
		{name: "body cannot be replayed", body: `{"model":"fixture-model","max_tokens":20}`, edit: func(r *http.Request) { r.GetBody = nil }},
		{name: "body copy fails", body: `{"model":"fixture-model","max_tokens":20}`, edit: func(r *http.Request) {
			r.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("fixture copy failure") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path
			if path == "" {
				path = "/v1/chat/completions"
			}
			req, err := http.NewRequestWithContext(entrybudget.WithSession(context.Background(), session), http.MethodPost, "https://example.test"+path, strings.NewReader(tc.body))
			require.NoError(t, err)
			if tc.edit != nil {
				tc.edit(req)
			}
			attempt, pricing, _, err := beginEntryBudget(req, channel, &config.EnvConfig{MaxRequestBodySize: 128})
			require.ErrorIs(t, err, entrybudget.ErrPricing)
			assert.Nil(t, attempt)
			assert.Nil(t, pricing)
		})
	}
	store, err := manager.Store()
	require.NoError(t, err)
	snapshot, err := store.Snapshot(context.Background(), policy, time.Now())
	require.NoError(t, err)
	assert.Zero(t, snapshot.Reserved)
	assert.Zero(t, snapshot.Spent)
}

func TestEntryBudgetResolvesGeminiModelFromRequestEndpoint(t *testing.T) {
	manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "gemini.db"))
	t.Cleanup(func() { _ = manager.Close() })
	policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000_000, RequestCapNanoUSD: 1_000_000_000}
	session, err := manager.Start(context.Background(), policy, "fixture-request")
	require.NoError(t, err)
	defer session.ParentDone()

	price := 1.0
	channel := &config.UpstreamConfig{ServiceType: "gemini", ModelCapabilities: map[string]config.UpstreamModelCapability{
		"fixture-model": {MaxOutputTokens: 40, Pricing: &config.ModelPricing{InputCacheMissPrice: &price, OutputPrice: &price}},
	}}
	body := `{"contents":[{"parts":[{"text":"Find a book"}]}]}`
	req, err := http.NewRequestWithContext(entrybudget.WithSession(context.Background(), session), http.MethodPost,
		"https://example.test/v1beta/models/fixture-model:generateContent", strings.NewReader(body))
	require.NoError(t, err)
	attempt, pricing, protocol, err := beginEntryBudget(req, channel, &config.EnvConfig{})
	require.NoError(t, err)
	require.NotNil(t, attempt)
	require.NotNil(t, pricing)
	assert.Equal(t, "gemini", protocol)
	assert.Equal(t, "fixture-model", attempt.Quote.Model)
	assert.Positive(t, attempt.Quote.Amount)
	zero := int64(0)
	require.NoError(t, attempt.Complete(&zero, "fixture_not_sent"))
}

func TestEntryBudgetErrorWritesOnlyLocalAdmissionRejections(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{entrylease.ErrConcurrency, http.StatusTooManyRequests, "proxy_concurrency_exceeded"},
		{entrylease.ErrRPM, http.StatusTooManyRequests, "proxy_rpm_exceeded"},
		{entrylease.ErrLeaseLost, http.StatusServiceUnavailable, "proxy_shared_admission_unavailable"},
		{entrybudget.ErrQuota, http.StatusTooManyRequests, "entry_budget_exceeded"},
		{entrybudget.ErrPricing, http.StatusBadRequest, "entry_budget_pricing_incomplete"},
		{entrybudget.ErrClosed, http.StatusServiceUnavailable, "entry_budget_unavailable"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(rec)
			assert.False(t, HandleEntryBudgetError(c, errors.New("unrelated fixture error")))
			assert.False(t, httpbridge.Writer(c).Written())
			assert.True(t, HandleEntryBudgetError(c, fmt.Errorf("local admission: %w", tc.err)))
			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.code, gjson.Get(rec.Body.String(), "error.type").String())
			original := rec.Body.String()
			assert.True(t, HandleEntryBudgetError(c, entrybudget.ErrShutdown))
			assert.Equal(t, original, rec.Body.String())
		})
	}
}
