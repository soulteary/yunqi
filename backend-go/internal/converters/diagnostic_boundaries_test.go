package converters

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestConversionRejectsChangedStructuredOutput(t *testing.T) {
	tests := []struct {
		name   string
		source string
		to     string
		target string
		want   ConversionDiagnostic
	}{
		{
			name:   "Claude schema removes required property",
			to:     "messages",
			source: `{"response_format":{"type":"json_schema","json_schema":{"schema":{"type":"object","required":["answer"]}}}}`,
			target: `{"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}}}`,
			want:   ConversionDiagnostic{Field: "structured_output.schema", Action: "rejected", Code: "schema_constraints_lost"},
		},
		{
			name:   "Gemini schema replaces JSON object mode",
			to:     "gemini",
			source: `{"response_format":{"type":"json_object"}}`,
			target: `{"generationConfig":{"responseJsonSchema":{"type":"object"}}}`,
			want:   ConversionDiagnostic{Field: "structured_output", Action: "rejected", Code: "structured_output_mode_changed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report, err := AnalyzeConversion([]byte(tc.source), []byte(tc.target), "chat", tc.to)
			var loss *ConversionLossError
			if !errors.As(err, &loss) {
				t.Fatalf("error = %v, want ConversionLossError", err)
			}
			want := []ConversionDiagnostic{tc.want}
			if report.Quality != "lossy" || !slices.Equal(report.Diagnostics, want) || !slices.Equal(loss.Report.Diagnostics, want) {
				t.Fatalf("returned report = %#v, error report = %#v, want %#v", report, loss.Report, want)
			}
			wantError := "protocol conversion rejected: " + tc.want.Field + " cannot be represented without loss"
			if err.Error() != wantError {
				t.Errorf("error = %q, want %q", err, wantError)
			}
		})
	}
}

func TestConversionRecognizesGeminiStructuredOutputAndMedia(t *testing.T) {
	tests := []struct {
		name   string
		source string
		target string
		want   []ConversionDiagnostic
	}{
		{
			name:   "JSON object output",
			source: `{"response_format":{"type":"json_object"}}`,
			target: `{"generationConfig":{"responseMimeType":"application/json"}}`,
			want:   []ConversionDiagnostic{{Field: "structured_output", Action: "preserved", Code: "mapped"}},
		},
		{
			name:   "response schema and two media parts",
			source: `{"response_format":{"type":"json_schema","json_schema":{"schema":{"type":"OBJECT"}}},"messages":[{"content":[{"type":"image_url"},{"type":"file"}]}]}`,
			target: `{"generationConfig":{"responseSchema":{"type":"OBJECT"}},"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}},{"fileData":{"mimeType":"application/pdf","fileUri":"gs://example/document.pdf"}}]}]}`,
			want: []ConversionDiagnostic{
				{Field: "structured_output", Action: "preserved", Code: "mapped"},
				{Field: "media", Action: "preserved", Code: "mapped"},
			},
		},
		{
			name:   "function response JSON remains ordinary data",
			source: `{"contents":[{"parts":[{"functionResponse":{"name":"catalog","response":{"type":"file","fileData":"ordinary application data"}}}]}]}`,
			target: `{}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report, err := AnalyzeConversion([]byte(tc.source), []byte(tc.target), "chat", "gemini")
			if err != nil || report.Quality != "partial" || !slices.Equal(report.Diagnostics, tc.want) {
				t.Fatalf("report = %#v, error = %v, want %v", report, err, tc.want)
			}
		})
	}
}

func TestConversionLimitsDroppedToolDiagnostics(t *testing.T) {
	type function struct {
		Name       string         `json:"name"`
		Parameters map[string]any `json:"parameters"`
	}
	functions := make([]function, 30)
	for i := range functions {
		functions[i] = function{
			Name:       fmt.Sprintf("lookup_%d", i),
			Parameters: map[string]any{"type": "object"},
		}
	}
	source, err := json.Marshal(map[string]any{"functions": functions})
	if err != nil {
		t.Fatal(err)
	}
	report, err := AnalyzeConversion(source, []byte(`{}`), "chat", "gemini")
	if err != nil || report.Quality != "lossy" || len(report.Diagnostics) != 24 {
		t.Fatalf("report = %#v, error = %v", report, err)
	}
	for i, got := range report.Diagnostics[:23] {
		want := ConversionDiagnostic{Field: fmt.Sprintf("tool_schema[%d]", i), Action: "dropped", Code: "tool_schema_lost"}
		if got != want {
			t.Errorf("diagnostic %d = %#v, want %#v", i, got, want)
		}
	}
	want := ConversionDiagnostic{Field: "tools", Action: "unverified", Code: "diagnostic_limit"}
	if got := report.Diagnostics[23]; got != want {
		t.Errorf("last diagnostic = %#v, want %#v", got, want)
	}
}

func TestConversionPreservesIdenticalToolSchemaAcrossFormats(t *testing.T) {
	source := []byte(`{"tools":[{"type":"function","function":{"name":"lookup","parameters":{"anyOf":[{"type":"number"},{"type":"string"}]}}}]}`)
	target := []byte(`{"tools":[{"functionDeclarations":[{"name":"lookup","parametersJsonSchema":{"anyOf":[{"type":"number"},{"type":"string"}]}}]}]}`)
	report, err := AnalyzeConversion(source, target, "chat", "gemini")
	want := []ConversionDiagnostic{{Field: "tool_schema[0]", Action: "preserved", Code: "copied"}}
	if err != nil || report.Quality != "partial" || !slices.Equal(report.Diagnostics, want) {
		t.Fatalf("report = %#v, error = %v, want %v", report, err, want)
	}

	target = []byte(`{"tools":[{"functionDeclarations":[{"name":"lookup","parametersJsonSchema":{"anyOf":[{"type":"number"}]}}]}]}`)
	report, err = AnalyzeConversion(source, target, "chat", "gemini")
	want = []ConversionDiagnostic{{Field: "tool_schema[0]", Action: "degraded", Code: "tool_schema_constraints_changed"}}
	if err != nil || report.Quality != "lossy" || !slices.Equal(report.Diagnostics, want) {
		t.Fatalf("report = %#v, error = %v, want %v", report, err, want)
	}
}
