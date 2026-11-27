package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type tenderStateReconcilerStub struct {
	keys    []entities.ProcurementKey
	rebuilt []entities.ProcurementKey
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

func (s *tenderStateReconcilerStub) RebuildTenderState(
	_ context.Context,
	key entities.ProcurementKey,
	_ entities.ProcurementFixtureSettings,
) error {

	s.rebuilt = append(s.rebuilt, key)
	return nil
}

func TestReconcileTenderStatesRebuildsEveryVisibleKeyOnce(t *testing.T) {
	store := &tenderStateReconcilerStub{keys: []entities.ProcurementKey{
		{Source: "a", ExternalID: "1"},
		{Source: "a", ExternalID: "2"},
		{Source: "b", ExternalID: "1"},
	}}

	count, err := reconcileTenderStates(t.Context(), store, entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
	}, 2)

	require.NoError(t, err)
	require.Equal(t, 3, count)
	require.Equal(t, store.keys, store.rebuilt)
}
