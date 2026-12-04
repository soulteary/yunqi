package guardrails

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type registryContractGuardrail struct {
	name     string
	priority int
	enabled  bool
	run      func([]byte, *Context) (*Result, error)
}

func (g registryContractGuardrail) Name() string  { return g.name }
func (g registryContractGuardrail) Priority() int { return g.priority }
func (g registryContractGuardrail) Enabled() bool { return g.enabled }

func (g registryContractGuardrail) PreCall(body []byte, ctx *Context) (*Result, error) {
	return g.run(body, ctx)
}

func (g registryContractGuardrail) PostCall(body []byte, ctx *Context) (*Result, error) {
	return g.run(body, ctx)
}

func TestRegistryExecutionReportsOutcomesAndRetainsLastSuccessfulBody(t *testing.T) {
	for _, tc := range []struct {
		stage string
		run   func(*Registry, []byte, *Context) ([]byte, []*ExecutionResult)
	}{
		{"pre", (*Registry).RunPreCall},
		{"post", (*Registry).RunPostCall},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			registry, ctx := setupRegistryExecutionContract(t)
			body, results := tc.run(registry, []byte("original"), ctx)
			meta := map[string]any{"fixture": true}
			require.Equal(t, []byte("rewritten"), body)
			require.Equal(t, []*ExecutionResult{
				{Guardrail: "disabled", Stage: tc.stage, Skipped: true, Reason: "disabled"},
				{Guardrail: "optional", Stage: tc.stage, Skipped: true, Reason: "opt-out"},
				{Guardrail: "rewrite", Stage: tc.stage, Modified: true, Message: "rewrite", Meta: meta},
				{Guardrail: "ordinary-error", Stage: tc.stage, FailOpen: true, Error: "fixture error"},
				{Guardrail: "panic", Stage: tc.stage, FailOpen: true, Error: "panic in panic"},
				{Guardrail: "observe", Stage: tc.stage},
				{Guardrail: "stop", Stage: tc.stage, Blocked: true, Message: "blocked", Meta: meta},
			}, results)
		})
	}
}

func setupRegistryExecutionContract(t *testing.T) (*Registry, *Context) {
	t.Helper()
	r := NewRegistry()
	r.Register(registryContractGuardrail{name: "disabled", priority: 1})
	r.Register(registryContractGuardrail{name: "optional", priority: 2, enabled: true})
	r.Register(registryContractGuardrail{name: "rewrite", priority: 3, enabled: true, run: func(body []byte, ctx *Context) (*Result, error) {
		require.Equal(t, "original", string(body))
		require.Equal(t, "fixture-channel", ctx.ChannelUID)
		return &Result{Modified: true, Payload: []byte("rewritten"), Response: []byte("rewritten"), Message: "rewrite", Meta: map[string]any{"fixture": true}}, nil
	}})
	r.Register(registryContractGuardrail{name: "ordinary-error", priority: 4, enabled: true, run: func(_ []byte, _ *Context) (*Result, error) {
		return &Result{Modified: true, Payload: []byte("discard"), Response: []byte("discard")}, errors.New("fixture error")
	}})
	r.Register(&panicGuardrail{name: "panic", priority: 5})
	r.Register(registryContractGuardrail{name: "observe", priority: 6, enabled: true, run: func(body []byte, _ *Context) (*Result, error) {
		require.Equal(t, "rewritten", string(body))
		return nil, nil
	}})
	r.Register(registryContractGuardrail{name: "stop", priority: 7, enabled: true, run: func(_ []byte, _ *Context) (*Result, error) {
		return &Result{Blocked: true, Message: "blocked", Meta: map[string]any{"fixture": true}}, nil
	}})
	r.Register(registryContractGuardrail{name: "after-stop", priority: 8, enabled: true, run: func(_ []byte, _ *Context) (*Result, error) {
		t.Fatal("processing continued after a blocking result")
		return nil, nil
	}})
	ctx := &Context{ChannelUID: "fixture-channel", Headers: make(http.Header)}
	ctx.Headers.Set(disabledGuardrailsHeader, " unknown, OPTIONAL , ")
	return r, ctx
}

func TestDefaultRegistrySnapshotsDoNotExposeRegisteredEntries(t *testing.T) {
	ResetDefaultRegistry()
	t.Cleanup(ResetDefaultRegistry)
	r := DefaultRegistry()
	require.Same(t, r, DefaultRegistry())
	r.Register(nil)
	r.Register(registryContractGuardrail{name: "first", priority: 1})
	r.Register(registryContractGuardrail{name: "second", priority: 2})
	r.Register(registryContractGuardrail{name: " FIRST ", priority: 3})

	items := r.List()
	require.Len(t, items, 2)
	require.Equal(t, "second", items[0].Name())
	require.Equal(t, " FIRST ", items[1].Name())
	items[0] = nil
	require.NotNil(t, r.List()[0])
	ResetDefaultRegistry()
	require.Empty(t, DefaultRegistry().List())
}
