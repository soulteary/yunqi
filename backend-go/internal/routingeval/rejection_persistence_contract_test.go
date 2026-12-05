package routingeval

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoutingEvaluationDecodeRejectsOversizedAndTrailingData(t *testing.T) {
	_, err := Decode(make([]byte, (4<<20)+1))
	require.ErrorContains(t, err, "dataset too large")
	first, err := json.Marshal(dataset(30))
	require.NoError(t, err)
	_, err = Decode(append(first, []byte(" {}")...))
	require.ErrorContains(t, err, "trailing evaluation data")
}

func TestRoutingEvaluationRejectsUnusableDatasetBoundaries(t *testing.T) {
	for _, test := range []struct {
		name, message string
		edit          func(*Dataset)
	}{
		{"invalid schema version", "invalid evaluation dataset", func(d *Dataset) { d.Version++ }},
		{"non-paired source", "paired measurement evidence is required", func(d *Dataset) { d.EvidenceSource = "single_run" }},
		{"invalid gates", "invalid evaluation gates", func(d *Dataset) { d.Gates.MinPairs = 29 }},
		{"non-finite cost", "invalid or duplicate paired case", func(d *Dataset) { d.Cases[0].Candidate.CostUSD = value(math.Inf(1)) }},
		{"too many strata", "too many evaluation strata", func(d *Dataset) {
			for i := range d.Cases {
				d.Cases[i].Stratum = fmt.Sprintf("fixture-%d", i)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := dataset(65)
			test.edit(&d)
			_, err := Evaluate(d)
			require.ErrorContains(t, err, test.message)
		})
	}
}

func TestRoutingEvaluationSeparatesUncertainQualityFromObservedRegression(t *testing.T) {
	d := dataset(30)
	for i := range d.Cases {
		d.Cases[i].Baseline.Quality = value(0.6)
		d.Cases[i].Candidate.Quality = value(0.5 + 0.2*float64(i%2))
	}
	report, err := Evaluate(d)
	require.NoError(t, err)
	require.Equal(t, "insufficient_evidence", report.Decision)
	require.Contains(t, report.Overall.Reasons, "quality_noninferiority_not_established")
	single, err := Evaluate(dataset(1))
	require.NoError(t, err)
	require.Contains(t, single.Overall.Reasons, "quality_interval_unavailable")
}

func newEvaluationContractStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store, err := NewStore(db)
	require.NoError(t, err)
	return store
}

func TestRoutingEvaluationRollsBackNewUploadWhenRetentionFails(t *testing.T) {
	store := newEvaluationContractStore(t)
	ctx := t.Context()
	old := dataset(30)
	for i := range RetentionLimit {
		_, err := store.db.ExecContext(ctx, "INSERT INTO routing_evaluations VALUES(?,?,?,?)", fmt.Sprintf("fixture-%d", i), "{}", "{}", 1)
		require.NoError(t, err)
	}
	_, err := store.db.ExecContext(ctx, "CREATE TRIGGER fixture_reject_prune BEFORE DELETE ON routing_evaluations BEGIN SELECT RAISE(ABORT, 'fixture retention failure'); END")
	require.NoError(t, err)
	_, err = store.Save(ctx, old)
	require.ErrorContains(t, err, "fixture retention failure")
	derived, err := Evaluate(old)
	require.NoError(t, err)
	_, err = store.Get(ctx, derived.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	items, err := store.List(ctx)
	require.NoError(t, err)
	require.Len(t, items, RetentionLimit)
}

func TestRoutingEvaluationStoreReportsMalformedRowsAndUnavailableStorage(t *testing.T) {
	_, err := NewStore(nil)
	require.ErrorContains(t, err, "evaluation persistence unavailable")
	store := newEvaluationContractStore(t)
	ctx := t.Context()
	_, err = store.Save(ctx, Dataset{})
	require.ErrorContains(t, err, "invalid evaluation dataset")
	saved, err := store.Save(ctx, dataset(30))
	require.NoError(t, err)
	_, err = store.Dataset(ctx, "malformed")
	require.ErrorIs(t, err, sql.ErrNoRows)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = store.Save(canceled, dataset(30))
	require.ErrorIs(t, err, context.Canceled)
	_, err = store.List(canceled)
	require.ErrorIs(t, err, context.Canceled)
	_, err = store.db.ExecContext(ctx, "UPDATE routing_evaluations SET report='invalid fixture JSON', dataset='invalid fixture JSON' WHERE id=?", saved.Report.ID)
	require.NoError(t, err)
	_, err = store.Get(ctx, saved.Report.ID)
	require.Error(t, err)
	_, err = store.Dataset(ctx, saved.Report.ID)
	require.Error(t, err)
	_, err = store.List(ctx)
	require.Error(t, err)
	_, err = store.db.ExecContext(ctx, "UPDATE routing_evaluations SET created_at='invalid timestamp' WHERE id=?", saved.Report.ID)
	require.NoError(t, err)
	_, err = store.List(ctx)
	require.Error(t, err)
}
