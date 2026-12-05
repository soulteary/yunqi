package metrics

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRequestHistoryValidatesRangeAndCursorBeforeReadingRows(t *testing.T) {
	store := requestHistoryValidationStore(t)
	now := time.Now()
	query := RequestHistoryQuery{APIType: "chat", Limit: 5, Since: now.Add(-time.Hour), Until: now}
	for _, tc := range []struct {
		name string
		edit func(*RequestHistoryQuery)
		err  string
	}{
		{"unknown protocol", func(q *RequestHistoryQuery) { q.APIType = "other" }, "invalid type"},
		{"backward range", func(q *RequestHistoryQuery) { q.Since = now.Add(time.Hour) }, "invalid history range or limit"},
		{"zero limit", func(q *RequestHistoryQuery) { q.Limit = 0 }, "invalid history range or limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := query
			tc.edit(&invalid)
			page, err := store.QueryRequestHistory(t.Context(), invalid)
			require.ErrorContains(t, err, tc.err)
			require.Empty(t, page.Records)
		})
	}
	for _, cursor := range []string{"?", strings.Repeat("A", 1025), historyValidationCursor(t, query, now, 8, 4)} {
		invalid := query
		invalid.Cursor = cursor
		page, err := store.QueryRequestHistory(t.Context(), invalid)
		require.ErrorIs(t, err, ErrHistoryCursor)
		require.Empty(t, page.Records)
	}
}

func TestRequestHistoryHonorsCanceledContextWithAndWithoutCursor(t *testing.T) {
	store := requestHistoryValidationStore(t)
	now := time.Now()
	query := RequestHistoryQuery{APIType: "chat", Limit: 5, Since: now.Add(-time.Hour), Until: now}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, cursor := range []string{"", historyValidationCursor(t, query, now, 1, 3)} {
		query.Cursor = cursor
		page, err := store.QueryRequestHistory(ctx, query)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, page.Records)
		require.Empty(t, page.NextCursor)
	}
}

func requestHistoryValidationStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 10})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func historyValidationCursor(t *testing.T, query RequestHistoryQuery, now time.Time, id, high int64) string {
	t.Helper()
	raw, err := json.Marshal(historyCursor{Filter: query.fingerprint(), Timestamp: now.Unix(), ID: id, HighID: high})
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(raw)
}
