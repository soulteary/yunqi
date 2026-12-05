package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStateCLIBacksUpVerifiesAndRestoresFixture(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	require.NoError(t, os.Mkdir(source, 0o700))
	settings := filepath.Join(root, "settings")
	require.NoError(t, os.Mkdir(settings, 0o700))
	configPath := filepath.Join(settings, "config.json")
	configContent := []byte("{\"configuration\":\"local-test\"}")
	stateContent := []byte("{\"lastRoute\":\"route-a\"}")
	require.NoError(t, os.WriteFile(configPath, configContent, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(source, "conversation_state.json"), stateContent, 0o600))

	bundle := filepath.Join(root, "bundle")
	var out bytes.Buffer
	args := []string{"backup", "--offline", "--config", configPath, "--statedir", source, "--output", bundle, "--external-snapshot", "fixture-reference"}
	require.NoError(t, run(args, &out))
	require.Contains(t, out.String(), "no service was started or reloaded")
	require.Error(t, run(args, io.Discard), "backup must preserve an existing bundle")

	out.Reset()
	require.NoError(t, run([]string{"verify", "--bundle", bundle}, &out))
	require.Contains(t, out.String(), "verified 2 files")
	require.Contains(t, out.String(), "external services are not included")

	destination := filepath.Join(root, "restored")
	restore := []string{"restore", "--bundle", bundle, "--output", destination}
	require.NoError(t, run(restore, io.Discard))
	assertRestoredStateFile(t, filepath.Join(destination, "config", "config.json"), configContent)
	assertRestoredStateFile(t, filepath.Join(destination, "state", "conversation_state.json"), stateContent)
	require.Error(t, run(restore, io.Discard), "restore must preserve an existing destination")
	assertRestoredStateFile(t, filepath.Join(destination, "config", "config.json"), configContent)

	require.NoError(t, os.WriteFile(filepath.Join(bundle, "state", "conversation_state.json"), []byte("corrupted"), 0o600))
	out.Reset()
	require.Error(t, run([]string{"verify", "--bundle", bundle}, &out))
	require.Empty(t, out.String())
	rejected := filepath.Join(root, "rejected")
	require.Error(t, run([]string{"restore", "--bundle", bundle, "--output", rejected}, io.Discard))
	require.NoDirExists(t, rejected)
}

func assertRestoredStateFile(t *testing.T, path string, expected []byte) {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, expected, content)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
