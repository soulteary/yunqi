package common

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/requestscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSendRequestRetainsResourceUntilResponseBodyCloses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "fixture response body")
	}))
	t.Cleanup(server.Close)
	var releases atomic.Int32
	source := requestscope.New(func() { releases.Add(1) })
	t.Cleanup(source.ParentDone)
	ctx := requestscope.WithSource(context.Background(), source)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	upstream := &config.UpstreamConfig{BaseURL: server.URL, ServiceType: "openai"}
	response, err := SendRequest(request, upstream, &config.EnvConfig{}, false, "Chat")
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	source.ParentDone()
	assert.Zero(t, releases.Load())
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	assert.Equal(t, "fixture response body", string(body))
	require.NoError(t, response.Body.Close())
	require.NoError(t, response.Body.Close())
	assert.EqualValues(t, 1, releases.Load())
	assert.ErrorIs(t, context.Cause(source.Context()), requestscope.ErrClosed)
}

func TestSendRequestReportsAnUnavailableResourceBeforeSending(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	resource := requestscope.New(nil)
	resource.Cancel(entrylease.ErrLeaseLost)
	lost := requestscope.WithSource(context.Background(), resource)
	closed := requestscope.New(nil)
	closed.ParentDone()
	generic := requestscope.WithSource(context.Background(), closed)
	manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "fixture.db"))
	t.Cleanup(func() { _ = manager.Close() })
	policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000, RequestCapNanoUSD: 1_000_000}
	session, err := manager.Start(context.Background(), policy, "fixture-request")
	require.NoError(t, err)
	closedBudget := entrybudget.WithSession(context.Background(), session)
	session.ParentDone()

	for _, tc := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{name: "lost lease cause", ctx: context.WithoutCancel(lost), want: entrylease.ErrLeaseLost},
		{name: "closed budget", ctx: closedBudget, want: entrybudget.ErrClosed},
		{name: "closed generic resource", ctx: generic, want: requestscope.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(tc.ctx, http.MethodGet, server.URL, nil)
			require.NoError(t, err)
			response, err := SendRequest(request, &config.UpstreamConfig{BaseURL: server.URL}, &config.EnvConfig{}, false, "Chat")
			assert.ErrorIs(t, err, tc.want)
			assert.Nil(t, response)
		})
	}
	assert.Zero(t, calls.Load())
}
