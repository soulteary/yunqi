package utils

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestMarshalJSONNoEscapePreservesLiteralCharactersAndReturnsEncodingError(t *testing.T) {
	got, err := MarshalJSONNoEscape(map[string]string{"input": "<fixture>&"})
	if err != nil || string(got) != `{"input":"<fixture>&"}` {
		t.Fatalf("unescaped JSON = %q, %v", got, err)
	}
	if data, err := MarshalJSONNoEscape(make(chan int)); data != nil || err == nil {
		t.Fatalf("unsupported value was encoded: %q, %v", data, err)
	}
}

func TestSimplifyToolsInJSONPreservesOtherFieldsAndInvalidBytes(t *testing.T) {
	bad := []byte(`{"tools":[`)
	if got := SimplifyToolsInJSON(bad); !bytes.Equal(got, bad) {
		t.Fatalf("invalid JSON changed from %q to %q", bad, got)
	}
	input := []byte(`{"model":"fixture","tools":[{"name":"lookup","description":"fixture","input_schema":{"type":"object"}}]}`)
	var data struct {
		Model string
		Tools json.RawMessage
	}
	got := SimplifyToolsInJSON(input)
	if err := json.Unmarshal(got, &data); err != nil || data.Model != "fixture" {
		t.Fatalf("simplified JSON = %s, %v", got, err)
	}
	if bytes.Contains(data.Tools, []byte("input_schema")) || !bytes.Contains(data.Tools, []byte("lookup")) {
		t.Fatalf("tools were not simplified: %s", data.Tools)
	}
}
