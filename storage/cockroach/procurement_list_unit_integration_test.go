package cockroach

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestRebuildTenderListAdmissionStateKeepsTheOldStateWhileRecomputing(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "list-state-" + rand.Text(), ExternalID: "1"}
	_, err := db.db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status)
		VALUES ($1, $2, '1', '{"status":"open","title":"Лицензия ПО"}'::JSONB, 'open')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1 AND external_id=$2",
			key.Source, key.ExternalID)
	})
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_list_unit (
			source, external_id, lot, public_source, number, title, customer, deadline_unix_nano, search_text,
			source_sort, title_sort, customer_sort, contract_format, admission_state, evaluation_state)
		VALUES ($1, $2, '1', 'x', '1', 't', 'c', 0, '', '\x00', '\x00', '\x00', 'unknown', 'excluded', 'current')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	state := func() (string, string) {
		var admission, evaluation *string
		require.NoError(t, db.db.QueryRowContext(ctx, `
			SELECT admission_state, evaluation_state FROM procurement_list_unit
			WHERE (source, external_id, lot) = ($1, $2, '1')
		`, key.Source, key.ExternalID).Scan(&admission, &evaluation))
		return deref(admission), deref(evaluation)
	}

	// no result row at all: nothing to keep
	require.NoError(t, db.rebuildTenderListAdmissionState(ctx, key))
	admission, evaluation := state()
	require.Empty(t, admission)
	require.Empty(t, evaluation)

	// a result being recomputed (admission NULL) keeps the stored state
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_list_unit SET admission_state='excluded', evaluation_state='current'
		WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification (source, external_id, input_version, pipeline_version, retry_at, admission)
		VALUES ($1, $2, 'input', 'v9', now(), NULL)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	require.NoError(t, db.rebuildTenderListAdmissionState(ctx, key))
	admission, evaluation = state()
	require.Equal(t, "excluded", admission)
	require.Equal(t, "current", evaluation)

	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET
			admission = '[{"lotId":"1","state":"admitted","evaluationState":"current"}]'::JSONB
		WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	require.NoError(t, db.rebuildTenderListAdmissionState(ctx, key))
	admission, evaluation = state()
	require.Equal(t, "excluded", admission, "a result with a retry scheduled cannot replace the last decision")
	require.Equal(t, "current", evaluation)

	// the new result replaces it
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET
			admission = '[{"lotId":"1","state":"admitted","evaluationState":"current"}]'::JSONB, retry_at = NULL
		WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	require.NoError(t, db.rebuildTenderListAdmissionState(ctx, key))
	admission, evaluation = state()
	require.Equal(t, "admitted", admission)
	require.Equal(t, "current", evaluation)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
