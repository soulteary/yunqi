package common

import (
	"net/http"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRacingBranchHeaderIntentStaysLocalUntilWrappedCommit(t *testing.T) {
	c, recorder := newBranchTestContext()
	real := httpbridge.Writer(c)
	branch := newRacingBranchWriter(real)
	guard := &streamTerminalWriter{ResponseWriter: branch, source: &upstreamTerminalBody{protocol: "chat"}, protocol: "chat"}
	httpbridge.SetWriter(c, guard)
	gate := racing.NewGate()
	setBranchContext(c, gate, racing.RolePrimary, 0)

	branch.Header().Set("X-Fixture", "selected")
	branch.WriteHeaderNow()
	assert.True(t, branch.Written())
	assert.Equal(t, http.StatusOK, branch.Status())
	assert.False(t, real.Written())
	assert.Empty(t, recorder.Header().Get("X-Fixture"))

	require.True(t, RacingClaimClientCommit(c))
	assert.Equal(t, 0, gate.ClaimedBy())
	assert.Equal(t, "selected", recorder.Header().Get("X-Fixture"))
	prefix := terminalGuardPrefixes["chat"]
	n, err := guard.WriteString(prefix)
	require.NoError(t, err)
	assert.Equal(t, len(prefix), n)
	assert.Equal(t, prefix, recorder.Body.String())
}

func TestRacingBranchWriteHeaderNowDelegatesOnlyAfterCommit(t *testing.T) {
	c, recorder := newBranchTestContext()
	real := httpbridge.Writer(c)
	loser := newRacingBranchWriter(real)
	loser.Discard()
	loser.WriteHeaderNow()
	assert.False(t, loser.Written())
	assert.False(t, real.Written())

	winner := newRacingBranchWriter(real)
	winner.Commit()
	winner.WriteHeader(http.StatusAccepted)
	winner.WriteHeaderNow()
	assert.True(t, real.Written())
	assert.Equal(t, http.StatusAccepted, recorder.Code)
	assert.Empty(t, recorder.Body.String())
}
