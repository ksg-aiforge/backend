package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type tenderStateReconcilerStub struct {
	keys       []entities.ProcurementKey
	rebuilt    []entities.ProcurementKey
	needed     bool
	prepared   bool
	completed  bool
	full       []entities.ProcurementKey
	forceBatch bool
	refreshes  []string
}

func (s *tenderStateReconcilerStub) PrepareTenderListProjection(
	_ context.Context,
	_ entities.ProcurementFixtureSettings,
	_ bool,
	forceBatch bool,
) (bool, error) {

	s.prepared = true
	s.forceBatch = forceBatch
	return s.needed, nil
}

func (s *tenderStateReconcilerStub) RefreshTenderProducts(_ context.Context, index string) error {
	s.refreshes = append(s.refreshes, index)
	return nil
}

func TestReconcileTenderStatesUsesFullLegacyRebuildWhenRequested(t *testing.T) {
	store := &tenderStateReconcilerStub{needed: true, keys: []entities.ProcurementKey{
		{Source: "legacy", ExternalID: "1"},
	}}
	count, err := reconcileTenderStates(t.Context(), store, entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
	}, 100, true, true)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.True(t, store.forceBatch)
	require.Equal(t, store.keys, store.full)
	require.Empty(t, store.rebuilt)
	require.Empty(t, store.refreshes)
	require.True(t, store.completed)
}

func (s *tenderStateReconcilerStub) RebuildTenderState(
	_ context.Context,
	key entities.ProcurementKey,
	_ entities.ProcurementFixtureSettings,
) error {

	s.full = append(s.full, key)
	return nil
}

func (s *tenderStateReconcilerStub) CompleteTenderListProjection(
	_ context.Context,
	_ entities.ProcurementFixtureSettings,
) error {

	s.completed = true
	return nil
}

func (s *tenderStateReconcilerStub) ListTenderStateKeys(
	_ context.Context,
	after entities.ProcurementKey,
	limit int,
) ([]entities.ProcurementKey, error) {

	start := 0
	if after != (entities.ProcurementKey{}) {
		for start < len(s.keys) && s.keys[start] != after {
			start++
		}
		if start < len(s.keys) {
			start++
		}
	}
	return s.keys[start:min(start+limit, len(s.keys))], nil
}

func (s *tenderStateReconcilerStub) RebuildTenderListProjection(
	_ context.Context,
	key entities.ProcurementKey,
) error {

	s.rebuilt = append(s.rebuilt, key)
	return nil
}

func TestReconcileTenderStatesRebuildsEveryVisibleKeyOnce(t *testing.T) {
	store := &tenderStateReconcilerStub{needed: true, keys: []entities.ProcurementKey{
		{Source: "a", ExternalID: "1"},
		{Source: "a", ExternalID: "2"},
		{Source: "b", ExternalID: "1"},
	}}

	count, err := reconcileTenderStates(t.Context(), store, entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
	}, 2, false, false)

	require.NoError(t, err)
	require.Equal(t, 3, count)
	require.Equal(t, store.keys, store.rebuilt)
	require.True(t, store.prepared)
	require.True(t, store.completed)
}

func TestReconcileTenderStatesRefreshesProductsForPreparedProjection(t *testing.T) {
	store := &tenderStateReconcilerStub{}
	count, err := reconcileTenderStates(t.Context(), store, entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
		Index:                "catalog",
	}, 100, false, false)
	require.NoError(t, err)
	require.Zero(t, count)
	require.True(t, store.prepared)
	require.False(t, store.completed)
	require.Empty(t, store.rebuilt)
	require.Equal(t, []string{"catalog"}, store.refreshes)
}
