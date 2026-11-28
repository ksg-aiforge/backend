package procurement

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	storecockroach "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

func TestTenderExportRowsRetriesWithoutDuplicates(t *testing.T) {
	now := tenderListSQLFixedNow()
	procedures := make([]entities.ProcurementReadProcedure, 10_001)
	for i := range procedures {
		procedures[i] = readProcedure(fmt.Sprintf("%05d", i+1), now.Add(time.Hour))
	}
	store := &tenderExportTestStore{tenderReadStore: &tenderReadStore{procedures: procedures}}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})
	rows, err := manager.ExportRows(t.Context(), now, TenderReadQuery{Page: 9, PageSize: 50})
	require.NoError(t, err)
	require.Len(t, rows, len(procedures))
	require.Equal(t, "00001", rows[0].Number)
	require.Equal(t, "10001", rows[len(rows)-1].Number)
	require.Equal(t, 2, store.reads)
	require.LessOrEqual(t, store.maxBatchSize, 500)
}

func TestTenderExportRowsStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	now := tenderListSQLFixedNow()
	store := &tenderExportTestStore{
		tenderReadStore: &tenderReadStore{procedures: []entities.ProcurementReadProcedure{
			readProcedure("1", now.Add(time.Hour)),
		}},
		cancelRead: cancel,
	}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})
	rows, err := manager.ExportRows(ctx, now, TenderReadQuery{})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, rows)
}

type tenderExportTestStore struct {
	*tenderReadStore

	reads        int
	maxBatchSize int
	cancelRead   context.CancelFunc
}

func (s *tenderExportTestStore) RunInReadTx(ctx context.Context, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	return fn(ctx)
}

func (s *tenderExportTestStore) ReadTenderExportPage(
	ctx context.Context,
	request entities.TenderListPageRequest,
) (entities.TenderListPage, error) {

	s.reads++
	return s.ReadTenderListPage(ctx, request)
}

func (s *tenderExportTestStore) ReadTenderListPageProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	now time.Time,
	keys []entities.ProcurementKey,
) ([]entities.ProcurementReadProcedure, error) {

	s.maxBatchSize = max(s.maxBatchSize, len(keys))
	if s.cancelRead != nil {
		s.cancelRead()
	}
	return s.tenderReadStore.ReadTenderListPageProcedures(ctx, settings, now, keys)
}

func TestTenderExportSQLMatchesList(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	manager := NewTenderReadManager(
		storecockroach.New(slog.Default(), db),
		tenderListSQLSettings(),
	)
	now := tenderListSQLFixedNow()
	for _, test := range tenderListSQLQueries() {
		t.Run(test.name, func(t *testing.T) {
			query := test.query
			query.Page, query.PageSize, query.PageToken = 1, 3, ""
			expected := make([]TenderExportRow, 0)
			for {
				page, err := manager.List(t.Context(), now, query)
				require.NoError(t, err)
				for _, item := range page.Items {
					expected = append(expected, tenderExportRow(item))
				}
				if page.NextPageToken == "" {
					break
				}
				require.NotEqual(t, query.PageToken, page.NextPageToken)
				query.PageToken = page.NextPageToken
			}
			actual, err := manager.ExportRows(t.Context(), now, test.query)
			require.NoError(t, err)
			require.Equal(t, expected, actual)
		})
	}
}

func TestTenderExportSQLExceedsListPageLimit(t *testing.T) {
	db := tenderListSQLDatabase(t)
	now := tenderListSQLFixedNow()
	deadline := now.Add(time.Hour)
	seed := fixtureSQL("tektorg", "export-00000", "Закупка", "Заказчик", deadline, "800")
	settings := tenderListSQLSettings()
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO catalog_search_index(name,attempt,lease_until,generation,document_count,completed_at)
		VALUES($1,'seed',now(),'g1',1,now())
	`, settings.Index)
	require.NoError(t, err)
	store := storecockroach.New(slog.Default(), db)
	needed, err := store.PrepareTenderListProjection(t.Context(), settings, false, false)
	require.NoError(t, err)
	require.True(t, needed)
	seedTenderListSQLFixture(t, db, seed, store, settings)

	_, err = db.ExecContext(t.Context(), `
		INSERT INTO procurement (
			source, external_id, number, summary, last_seen, status, card_hash,
			qualification_summary, analysis_pending
		)
		SELECT p.source, keys.id, keys.id, p.summary, p.last_seen, p.status, p.card_hash,
			jsonb_set(p.qualification_summary, '{read,card,number}', to_jsonb(keys.id)),
			p.analysis_pending
		FROM procurement p CROSS JOIN (
			SELECT 'export-' || lpad(i::STRING, 5, '0') AS id FROM generate_series(1,10000) AS seq(i)
		) keys
		WHERE p.external_id='export-00000'
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO procurement_list_unit (
			source, external_id, lot, public_source, number, title, customer,
			published_unix_nano, deadline_unix_nano, nmc, search_text, source_sort,
			title_sort, customer_sort, contract_format, has_tech_spec,list_visible,list_public_status,
			list_status_rank,list_score,list_queue_score,list_queue_nmc,list_payment_risk,list_vendor_risk,
			list_vendors,list_vendor_sort,list_published_unix_nano,list_lot_number,list_settings_fingerprint,
			admission_state,evaluation_state,list_software_verdict,list_nmc_state
		)
		SELECT u.source,p.external_id,u.lot,u.public_source,p.number,u.title,u.customer,
			u.published_unix_nano,u.deadline_unix_nano,u.nmc,u.search_text,u.source_sort,
			u.title_sort,u.customer_sort,u.contract_format,u.has_tech_spec,u.list_visible,u.list_public_status,
			u.list_status_rank,u.list_score,u.list_queue_score,u.list_queue_nmc,u.list_payment_risk,u.list_vendor_risk,
			u.list_vendors,u.list_vendor_sort,u.list_published_unix_nano,u.list_lot_number,u.list_settings_fingerprint,
			u.admission_state,u.evaluation_state,u.list_software_verdict,u.list_nmc_state
		FROM procurement_list_unit u CROSS JOIN procurement p
		WHERE u.external_id='export-00000' AND p.external_id<>'export-00000'
	`)
	require.NoError(t, err)
	require.NoError(t, store.CompleteTenderListProjection(t.Context(), settings))

	manager := NewTenderReadManager(
		store,
		settings,
	)
	started := time.Now()
	rows, err := manager.ExportRows(t.Context(), now, TenderReadQuery{Sources: []string{"tektorg"}})
	require.NoError(t, err)
	require.Len(t, rows, 10_001)
	require.Equal(t, "export-00000", rows[0].Number)
	require.Equal(t, "export-10000", rows[10_000].Number)
	t.Logf("selected %d rows from CockroachDB in %s", len(rows), time.Since(started))
}
