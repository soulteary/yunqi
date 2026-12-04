package thinkingcache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestThinkingCacheReloadsEvictedEntriesAndPreservesStateOnInvalidDatabase(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	const session = "fixture-session"
	root := t.TempDir()
	first := filepath.Join(root, "first.sqlite")
	second := filepath.Join(root, "second.sqlite")
	invalid := filepath.Join(root, "not-a-database.sqlite")
	cfg := Config{DBPath: first, TTL: 4 * time.Hour}
	require.NoError(t, Configure(cfg))
	content := []interface{}{map[string]interface{}{"type": "text", "text": "answer"}}
	require.True(t, StoreClaudeThinkingForContent(session, content, "fixture reasoning"))
	require.True(t, StoreResponsesReasoning(session, "rs_current", "fixture encrypted reasoning"))
	require.True(t, StoreResponsesReasoning(session, "rs_old", "fixture old encrypted reasoning"))

	globalStore.mu.Lock()
	clear(globalStore.entries)
	globalStore.mu.Unlock()
	thinking, ok := LookupLatestClaudeThinkingForSession(session)
	require.True(t, ok)
	require.Equal(t, "fixture reasoning", thinking)
	thinking, ok = LookupClaudeThinkingForContent(session, content)
	require.True(t, ok)
	require.Equal(t, "fixture reasoning", thinking)
	assertCurrentEncryptedReasoning(t, session)

	oldKey := cacheKey(session, responsesReasoningFingerprintPrefix+"rs_old")
	_, err := globalStore.db.Exec(`UPDATE claude_thinking_cache SET updated_at = ? WHERE cache_key = ?`, time.Now().Add(-2*time.Hour).Unix(), oldKey)
	require.NoError(t, err)
	cfg.TTL = time.Hour
	require.NoError(t, Configure(cfg))
	missing, ok := LookupResponsesReasoning(session, "rs_old")
	require.False(t, ok)
	require.Empty(t, missing)
	assertCurrentEncryptedReasoning(t, session)

	require.NoError(t, os.WriteFile(invalid, []byte("this file has no SQLite database header"), 0o600))
	require.Error(t, Configure(Config{DBPath: invalid, TTL: time.Hour}))
	assertCurrentEncryptedReasoning(t, session)

	require.NoError(t, Configure(Config{DBPath: second, TTL: time.Hour}))
	missing, ok = LookupResponsesReasoning(session, "rs_current")
	require.False(t, ok)
	require.Empty(t, missing)
	require.NoError(t, Close())
	require.NoError(t, Close())
	require.NoError(t, Configure(cfg))
	assertCurrentEncryptedReasoning(t, session)
	missing, ok = LookupResponsesReasoning(session, "rs_old")
	require.False(t, ok)
	require.Empty(t, missing)
}

func assertCurrentEncryptedReasoning(t *testing.T, session string) {
	t.Helper()
	value, ok := LookupResponsesReasoning(session, "rs_current")
	require.True(t, ok)
	require.Equal(t, "fixture encrypted reasoning", value)
}

func TestThinkingCacheEvictsOldestEntryAtCapacity(t *testing.T) {
	const session = "fixture-session"
	store := &cacheStore{entries: make(map[string]cacheEntry), ttl: time.Hour}
	now := time.Now()
	for i := 0; i < defaultMaxEntries; i++ {
		item := fmt.Sprintf("item-%d", i)
		fingerprint := responsesReasoningFingerprintPrefix + item
		store.entries[cacheKey(session, fingerprint)] = cacheEntry{
			EncryptedContent: item,
			UpdatedAt:        now.Add(time.Duration(i-defaultMaxEntries) * time.Millisecond),
		}
	}

	store.storeEncrypted(session, responsesReasoningFingerprintPrefix+"item-new", "fixture new encrypted reasoning")
	require.Len(t, store.entries, defaultMaxEntries)
	_, ok := store.lookupEncrypted(session, responsesReasoningFingerprintPrefix+"item-0")
	require.False(t, ok)
	value, ok := store.lookupEncrypted(session, responsesReasoningFingerprintPrefix+"item-1")
	require.True(t, ok)
	require.Equal(t, "item-1", value)
	value, ok = store.lookupEncrypted(session, responsesReasoningFingerprintPrefix+"item-new")
	require.True(t, ok)
	require.Equal(t, "fixture new encrypted reasoning", value)
}
