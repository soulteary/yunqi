package redaction

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDiagnosticBodyRedactsNestedMediaIdentityAndObservedCredentials(t *testing.T) {
	const fixtureKey = "fixture-vendor-opaque-token"
	Configure([]string{fixtureKey})
	t.Cleanup(func() { Configure(nil) })
	before := []byte(`{"message":"ordinary text","rows":[{"input_audio":"audio bytes","email":"fixture@example.test","value":"fixture-vendor-opaque-token"}],"data":{"raw":"opaque file"},"counter":9007199254740993}`)
	require.JSONEq(t, `{
		"message":"ordinary text",
		"rows":[{"input_audio":"[OMITTED:media]","email":"[REDACTED]","value":"[REDACTED]"}],
		"data":"[OMITTED:media]","counter":9007199254740993
	}`, string(BodyJSON(before)))
	require.Contains(t, string(BodyJSON(before)), "9007199254740993")
	require.Equal(t, "[OMITTED: non-JSON body, 4 bytes]", string(BodyJSON([]byte("text"))))
}

func TestAttemptObservationTracksActualAuthenticationAndDiscardsOtherHeaders(t *testing.T) {
	Configure(nil)
	t.Cleanup(func() { Configure(nil) })
	req, err := http.NewRequest(http.MethodGet, "https://fixture-user@upstream.example.test?api_key=fixture-query-secret&label=ordinary-query-value", nil)
	require.NoError(t, err)
	req.SetBasicAuth("fixture-basic-user", "fixture-basic-secret")
	req.Header.Set("Proxy-Authorization", "Bearer fixture-proxy-secret")
	req.Header.Add("X-API-Key", "fixture-header-secret")
	req.Header.Add("X-API-Key", "")
	req.Header.Set("Cookie", "session=ordinary-forwarded-cookie")
	req.Header.Set("X-Request-ID", "ordinary-request-identifier")
	ObserveRequest(req)
	for _, secret := range []string{"fixture-user", "fixture-basic-user", "fixture-basic-secret", "fixture-proxy-secret", "fixture-header-secret", "fixture-query-secret"} {
		require.Equal(t, Mask, String(secret))
	}
	for _, value := range []string{"ordinary-query-value", "ordinary-forwarded-cookie", "ordinary-request-identifier"} {
		require.Equal(t, value, String(value))
	}
	for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-Api-Key", "X-Client-Token", "X-Client-Secret"} {
		require.True(t, SensitiveHeader(name), name)
	}
	require.False(t, SensitiveHeader("X-Request-ID"))
}

type failingDiagnosticDestination struct {
	err    error
	closed bool
}

func (f *failingDiagnosticDestination) Write([]byte) (int, error) { return 0, f.err }
func (f *failingDiagnosticDestination) Close() error              { f.closed = true; return f.err }

func TestDiagnosticWriterReturnsDestinationErrorsAndClosesWhenSupported(t *testing.T) {
	destinationError := errors.New("synthetic output failure")
	target := &failingDiagnosticDestination{err: destinationError}
	safe := Writer(target)
	written, err := safe.Write([]byte("fixture"))
	require.ErrorIs(t, err, destinationError)
	require.Zero(t, written)
	require.ErrorIs(t, safe.(io.Closer).Close(), destinationError)
	require.True(t, target.closed)
	require.NoError(t, Writer(&bytes.Buffer{}).(io.Closer).Close())
}

func TestDiagnosticStreamClearsErrorStateAtEventBoundary(t *testing.T) {
	Configure([]string{oddKey})
	t.Cleanup(func() { Configure(nil) })
	var safe SSELineRedactor
	comment := ": upstream keepalive"
	require.Equal(t, comment, safe.Line(comment))
	require.Equal(t, "event: response.failed", safe.Line("event: response.failed"))
	require.NotContains(t, safe.Line(`data: {"message":"`+oddKey+`"}`), oddKey)
	require.Equal(t, "", safe.Line(""))
	require.NotContains(t, safe.Line(`data: {"type":"response.failed","error":"`+oddKey+`"}`), oddKey)
	success := `data: {"type":"response.output_text.delta","delta":"` + oddKey + `"}`
	require.Equal(t, success, safe.Line(success))
	require.Equal(t, "data: [DONE]", safe.Line("data: [DONE]"))
}

func TestStagedRedactionPreservesPreviouslyObservedValuesAndRestoresSnapshot(t *testing.T) {
	const baseline = "fixture-before-startup"
	const staged = "fixture-staged-startup"
	const attempted = "fixture-attempted-after-startup"
	Configure([]string{baseline})
	t.Cleanup(func() { Configure(nil) })

	restore := Enable([]string{staged})
	Add([]string{attempted})
	ObserveRequest(nil)
	require.Equal(t, Mask, String(baseline))
	require.Equal(t, Mask, String(staged))
	require.Equal(t, Mask, String(attempted))

	restore()
	require.Equal(t, Mask, String(baseline))
	require.Equal(t, staged, String(staged))
	require.Equal(t, attempted, String(attempted))
}
