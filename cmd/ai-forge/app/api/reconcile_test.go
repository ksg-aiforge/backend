package api

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type legacyAnalysisBatch struct {
	processed int
	remaining bool
	err       error
}

type legacyAnalysisReconcilerStub struct {
	batches []legacyAnalysisBatch
	calls   int
}

func (s *legacyAnalysisReconcilerStub) ReconcileLegacyTenderAnalysis(
	context.Context,
	string,
	int,
) (int, bool, error) {

	batch := s.batches[s.calls]
	s.calls++
	return batch.processed, batch.remaining, batch.err
}

func TestReconcileLegacyTenderAnalysisBlocksUntilEveryBatchIsClassified(t *testing.T) {
	store := &legacyAnalysisReconcilerStub{batches: []legacyAnalysisBatch{
		{processed: 100, remaining: true},
		{processed: 20, remaining: false},
	}}

	err := reconcileLegacyTenderAnalysis(t.Context(), store, "qualification-v1")

	require.NoError(t, err)
	require.Equal(t, 2, store.calls)
}

func TestReconcileLegacyTenderAnalysisFailsClosed(t *testing.T) {
	wantErr := errors.New("database unavailable")
	store := &legacyAnalysisReconcilerStub{batches: []legacyAnalysisBatch{{err: wantErr}}}

	err := reconcileLegacyTenderAnalysis(t.Context(), store, "qualification-v1")

	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 1, store.calls)
}
