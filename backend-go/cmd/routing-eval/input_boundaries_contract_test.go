package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoutingEvaluationCLIRejectsUnreadableAndInvalidDatasets(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, contents, errorText string
	}{
		{"unknown fields", "{\"unknownField\":true}", "invalid evaluation schema"},
		{"trailing data", "{} {}", "trailing evaluation data"},
		{"valid JSON without paired measurements", "{}", "invalid evaluation dataset"},
		{"oversize file", strings.Repeat(" ", (4<<20)+1), "dataset too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(dir, "dataset.json")
			require.NoError(t, os.WriteFile(file, []byte(tc.contents), 0o600))
			var out bytes.Buffer
			require.ErrorContains(t, run([]string{"--input", file}, &out), tc.errorText)
			require.Empty(t, out.String(), "an invalid dataset must not emit a report")
		})
	}
	var out bytes.Buffer
	require.ErrorIs(t, run([]string{"--input", filepath.Join(dir, "missing.json")}, &out), os.ErrNotExist)
	require.Empty(t, out.String())
	require.Error(t, run([]string{"--input", dir}, &out), "a directory must not be read as a paired dataset")
}
