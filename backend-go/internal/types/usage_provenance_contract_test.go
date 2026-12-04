package types

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCaptureUsageSourceKeepsOnlyProtocolMeteringAndDetachesSnapshot(t *testing.T) {
	for _, tt := range []struct{ protocol, body, want string }{
		{"responses", `{"output":"private request content","usage":{"input_tokens":9007199254740993,"details":{"reasoning_tokens":3,"debug":"private diagnostic"}}}`, `{"input_tokens":9007199254740993,"details":{"reasoning_tokens":3,"debug":"[redacted]"}}`},
		{"gemini", `{"candidates":[{"content":"private answer"}],"usage":{"promptTokenCount":99},"usageMetadata":{"promptTokenCount":6,"promptTokensDetails":[{"modality":"TEXT","tokenCount":6},null,true]}}`, `{"promptTokenCount":6,"promptTokensDetails":[{"modality":"[redacted]","tokenCount":6},null,true]}`},
	} {
		t.Run(tt.protocol, func(t *testing.T) {
			usage := &Usage{InputTokens: 6, OutputTokens: 2}
			CaptureUsageSource(usage, tt.protocol, []byte(tt.body))
			require.NotNil(t, usage.Provenance)
			usage.Provenance.EstimatedFields = []string{"output_tokens"}
			snapshot := usage.AccountingProvenance()
			require.Equal(t, "provider", snapshot.UsageSource)
			require.Equal(t, tt.protocol, snapshot.Protocol)
			require.JSONEq(t, tt.want, string(snapshot.RawUsage))
			if tt.protocol == "responses" {
				require.Contains(t, string(snapshot.RawUsage), "9007199254740993")
			}
			require.NotContains(t, string(snapshot.RawUsage), "private")
			snapshot.EstimatedFields[0] = "edited"
			snapshot.RawUsage[0] = '['
			require.Equal(t, []string{"output_tokens"}, usage.AccountingProvenance().EstimatedFields)
			require.JSONEq(t, tt.want, string(usage.AccountingProvenance().RawUsage))
			wire, err := json.Marshal(usage)
			require.NoError(t, err)
			require.NotContains(t, string(wire), "provenance")
			require.NotContains(t, string(wire), "9007199254740993")
		})
	}
}

func TestUsageProvenanceEnforcesMeteringStructureBounds(t *testing.T) {
	fields := make(map[string]int, 257)
	for i := 0; i < 257; i++ {
		fields[fmt.Sprintf("meter%03d", i)] = i
	}
	fieldOverflow, err := json.Marshal(fields)
	require.NoError(t, err)
	arrayOverflow, err := json.Marshal(map[string][]int{"values": make([]int, 257)})
	require.NoError(t, err)
	// Redaction can grow little empty strings, so enforce the limit on both the
	// provider wire object and the sanitized snapshot.
	expanding := make([][]string, 50)
	for i := range expanding {
		expanding[i] = make([]string, 180)
	}
	redactionOverflow, err := json.Marshal(map[string][][]string{"values": expanding})
	require.NoError(t, err)
	require.Less(t, len(redactionOverflow), 64<<10)
	for _, tt := range []struct {
		description string
		raw         []byte
	}{
		{"empty", nil}, {"null", []byte(`null`)}, {"invalid object", []byte(`{`)}, {"array envelope", []byte(`[]`)},
		{"oversized wire value", []byte(`{"tokens":"` + strings.Repeat("x", 64<<10) + `"}`)},
		{"invalid key characters", []byte(`{"meter-private":3}`)},
		{"overlong field name", []byte(`{"` + strings.Repeat("a", 65) + `":4}`)},
		{"deeply nested arrays", []byte(`{"values":` + strings.Repeat("[", 10) + `1` + strings.Repeat("]", 10) + `}`)},
		{"too many fields", fieldOverflow}, {"too many array values", arrayOverflow}, {"oversized sanitized value", redactionOverflow},
	} {
		t.Run(tt.description, func(t *testing.T) { require.Empty(t, SanitizeRawUsage(tt.raw)) })
	}
	usage := &Usage{}
	CaptureUsageSource(usage, "responses", []byte(`{"usage":{"bad-meter":2}}`))
	require.Equal(t, &UsageProvenance{UsageSource: "unknown", Protocol: "responses", Reason: "raw_usage_limit_exceeded"}, usage.AccountingProvenance())
	usage.Provenance = &UsageProvenance{UsageSource: "provider", RawUsage: fieldOverflow}
	require.Equal(t, &UsageProvenance{UsageSource: "unknown", Reason: "raw_usage_limit_exceeded"}, usage.AccountingProvenance())
	require.Equal(t, "provider", usage.Provenance.UsageSource)
}

func TestCaptureUsageSourceLeavesExistingEstimateWhenMeteringIsAbsent(t *testing.T) {
	var nilUsage *Usage
	CaptureUsageSource(nilUsage, "messages", nil)
	require.Equal(t, &UsageProvenance{UsageSource: "unknown", Reason: "source_not_captured"}, nilUsage.AccountingProvenance())
	usage := &Usage{Provenance: &UsageProvenance{UsageSource: "estimated", EstimatedFields: []string{"input_tokens"}}}
	for _, body := range []string{`{`, `{"content":"no metering"}`, `{"usage":null}`, `{"usage":[]}`, `{"usage":"` + strings.Repeat("x", 64<<10) + `"}`} {
		CaptureUsageSource(usage, "messages", []byte(body))
		require.Equal(t, "estimated", usage.AccountingProvenance().UsageSource)
		require.Equal(t, []string{"input_tokens"}, usage.AccountingProvenance().EstimatedFields)
	}
	usage.Provenance = &UsageProvenance{EstimatedFields: []string{"input_tokens"}}
	require.Equal(t, "unknown", usage.AccountingProvenance().UsageSource)
}
