package main

import (
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamVerifierCLIChild(t *testing.T) {
	if os.Getenv("YUNQI_TEST_STREAM_VERIFIER_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			main()
		}
	}
	t.Fatal("missing stream verifier arguments")
}

func TestStreamVerifierCLIReportsAndRedactsBothSidesOfAMismatch(t *testing.T) {
	const proxyKey, upstreamKey = "fixture-private-proxy-token", "fixture-private-upstream-token"
	proxyBody := streamFixture("5", `{"output_tokens":7,"cache_creation_input_tokens":3}`)
	proxyBody = strings.Replace(proxyBody, "hello", proxyKey, 1)
	upstreamBody := streamFixture("6", `{"output_tokens":8,"cache_creation_input_tokens":1}`)
	upstreamBody = strings.Replace(upstreamBody, "hello", upstreamKey+" plus extra", 1)
	proxy := serveStream(t, proxyBody, false)
	upstream := serveStream(t, upstreamBody, false)
	args := []string{"-proxy", proxy.URL, "-proxy-key", proxyKey, "-upstream", upstream.URL, "-upstream-key", upstreamKey, "-model", "fixture-model", "-v"}
	require.Equal(t, 1, runCLI(args))
	command := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestStreamVerifierCLIChild$", "--"}, args...)...)
	command.Env = append(os.Environ(), "YUNQI_TEST_STREAM_VERIFIER_CHILD=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 1, exit.ExitCode())
	log := string(output)
	require.Contains(t, log, "input_tokens: 代理 5 vs 上游 6")
	require.Contains(t, log, "output_tokens: 代理 7 vs 上游 8")
	require.Contains(t, log, "cache_creation_input_tokens: 代理 3 vs 上游 1")
	require.Contains(t, log, "内容不一致")
	require.Contains(t, log, "[REDACTED] plus extra")
	require.NotContains(t, log, proxyKey)
	require.NotContains(t, log, upstreamKey)
}

func TestStreamVerifierCLIRejectsInvalidProxyAndPositionalArguments(t *testing.T) {
	require.Equal(t, 2, runCLI([]string{"fixture-positional"}))
	require.Equal(t, 1, runCLI([]string{"-proxy", "fixture.invalid", "-proxy-key", "fixture-key", "-model", "fixture-model"}))
}

func TestStreamVerifierReportsMissingUsageOnEachSide(t *testing.T) {
	proxy := serveStream(t, "data: [DONE]\n\n", false)
	upstream := serveStream(t, "data: {\"type\":\"message_stop\"}\n\n", false)
	args := []string{"-proxy", proxy.URL, "-proxy-key", "fixture-proxy", "-upstream", upstream.URL,
		"-upstream-key", "fixture-upstream", "-model", "fixture-model"}
	require.Equal(t, 1, runCLI(args))
	command := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestStreamVerifierCLIChild$", "--"}, args...)...)
	command.Env = append(os.Environ(), "YUNQI_TEST_STREAM_VERIFIER_CHILD=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 1, exit.ExitCode())
	log := string(output)
	require.Contains(t, log, "代理缺少 usage 数据")
	require.Contains(t, log, "上游缺少 usage 数据")
	require.Contains(t, log, "代理问题:")
	require.Contains(t, log, "上游问题:")
}

func TestStreamVerifierTokenCountsAcceptIntegersAndRejectOverflow(t *testing.T) {
	for _, test := range []struct {
		input any
		count int64
		ok    bool
	}{
		{7, 7, true},
		{int64(math.MaxInt64), math.MaxInt64, true},
		{-1, -1, false},
		{int64(-1), -1, false},
		{float64(math.MaxInt64), 0, false},
	} {
		count, ok := tokenCount(test.input)
		require.Equal(t, test.count, count)
		require.Equal(t, test.ok, ok)
	}
}
