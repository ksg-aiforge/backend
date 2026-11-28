package procurement

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	pkgcockroach "git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/storage"
	storecockroach "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

const tenderListSQLGolden = "testdata/tender_list_sql_acceptance.json"

func tenderListSQLFixedNow() time.Time {
	return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
}

type tenderListSQLExpected struct {
	Name        string   `json:"name"`
	IDs         []string `json:"ids"`
	ItemsSHA256 string   `json:"itemsSha256"`
}

type tenderListSQLFixture struct {
	Source         string
	ExternalID     string
	Title          string
	Customer       string
	Deadline       time.Time
	Published      time.Time
	Price          *string
	Currency       string
	ContractFormat string
	Status         entities.ProcurementStatus
	Pending        bool
	Admissions     []entities.QualificationAdmission
	Lots           []entities.ProcurementLot
	SeparateLots   bool
	TechSpecLots   []string
	Matches        map[string]tenderListSQLMatch
}

type tenderListSQLMatch struct {
	Payment string
	Vendor  string
	Total   string
	Ready   bool
}

type tenderListSQLSortCase struct {
	name string
	sort TenderSort
}

// TestTenderListSQLAcceptance compares the public manager contract with a golden
// captured from the pre-SQL list algorithm. It deliberately exercises the real
// Cockroach storage boundary used by the candidate implementation.
func TestTenderListSQLAcceptance(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)

	manager := NewTenderReadManager(
		storecockroach.New(slog.Default(), db),
		tenderListSQLSettings(),
	)
	queries := tenderListSQLQueries()
	actual := make([]tenderListSQLExpected, 0, len(queries))
	for _, test := range queries {
		result, err := manager.List(t.Context(), tenderListSQLFixedNow(), test.query)
		require.NoError(t, err, test.name)
		items, err := json.Marshal(result.Items)
		require.NoError(t, err, test.name)
		ids := make([]string, len(result.Items))
		for i := range result.Items {
			ids[i] = result.Items[i].ID
		}
		actual = append(actual, tenderListSQLExpected{
			Name: test.name, IDs: ids,
			ItemsSHA256: fmt.Sprintf("%x", sha256.Sum256(items)),
		})
	}

	if os.Getenv("UPDATE_TENDER_LIST_SQL_GOLDEN") == "1" {
		encoded, err := json.MarshalIndent(actual, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Clean(tenderListSQLGolden), append(encoded, '\n'), 0o644))
	}

	expectedRaw, err := os.ReadFile(filepath.Clean(tenderListSQLGolden))
	require.NoError(t, err, "generate the baseline with UPDATE_TENDER_LIST_SQL_GOLDEN=1")
	var expected []tenderListSQLExpected
	require.NoError(t, json.Unmarshal(expectedRaw, &expected))
	require.Len(t, actual, len(expected))
	for i := range expected {
		require.Equal(t, expected[i], actual[i], expected[i].Name)
	}
}

func TestTenderListSQLCountMatchesUnpaginatedFilteredResult(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	manager := NewTenderReadManager(storecockroach.New(slog.Default(), db), tenderListSQLSettings())
	for _, test := range append(tenderListSQLQueries(), struct {
		name  string
		query TenderReadQuery
	}{name: "zero", query: TenderReadQuery{Text: "definitely-missing"}}) {
		t.Run(test.name, func(t *testing.T) {
			query := test.query
			query.Page, query.PageSize, query.PageToken = 1, 10_000, ""
			list, err := manager.List(t.Context(), tenderListSQLFixedNow(), query)
			require.NoError(t, err)
			total, err := manager.Count(t.Context(), tenderListSQLFixedNow(), test.query)
			require.NoError(t, err)
			require.Equal(t, int32(len(list.Items)), total)
		})
	}
}

func TestTenderListSQLUsesLastCompletedAdmission(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	ctx, now := t.Context(), tenderListSQLFixedNow()
	settings := tenderListSQLSettings()
	store := storecockroach.New(slog.Default(), db)
	reader := NewTenderReadManager(store, settings)
	key := entities.ProcurementKey{Source: "tektorg", ExternalID: "admission-lifecycle"}
	fixture := fixtureSQL(key.Source, key.ExternalID, "Два лота", "Заказчик", now.Add(time.Hour), "1000")
	fixture.SeparateLots = true
	fixture.Lots = []entities.ProcurementLot{
		{ID: "lot-2", Number: "2", Subject: "Первый лот"},
		{ID: "lot-10", Number: "10", Subject: "Второй лот"},
	}
	fixture.Admissions = []entities.QualificationAdmission{
		tenderListSQLAdmission("lot-2", entities.QualificationAdmitted),
		tenderListSQLAdmission("lot-10", entities.QualificationReview),
	}
	seedTenderListSQLFixture(t, db, fixture, store, settings)
	query := TenderReadQuery{Text: key.ExternalID, Sources: []string{key.Source}, Page: 1, PageSize: 10}

	check := func(expected map[string]string) {
		t.Helper()
		list, err := reader.List(ctx, now, query)
		require.NoError(t, err)
		total, err := reader.Count(ctx, now, query)
		require.NoError(t, err)
		require.Equal(t, int32(len(expected)), total)
		statuses := make(map[string]string, len(list.Items))
		for _, item := range list.Items {
			actualKey, lot, parseErr := tenderID(item.ID)
			require.NoError(t, parseErr)
			require.Equal(t, key, actualKey)
			statuses[lot] = item.Status
		}
		require.Equal(t, expected, statuses)
	}
	writeResult := func(retryAt *time.Time, decisions ...entities.QualificationAdmission) {
		t.Helper()
		_, err := db.ExecContext(ctx, `
			UPDATE procurement_qualification SET admission=$3::JSONB, retry_at=$4
			WHERE (source,external_id)=($1,$2)
		`, key.Source, key.ExternalID, mustJSON(t, decisions), retryAt)
		require.NoError(t, err)
		require.NoError(t, store.RebuildTenderState(ctx, key, settings))
	}

	check(map[string]string{"lot-2": "new"})
	query.Text = "pending"
	list, err := reader.List(ctx, now, query)
	require.NoError(t, err)
	require.Empty(t, list.Items)
	total, err := reader.Count(ctx, now, query)
	require.NoError(t, err)
	require.Zero(t, total)
	query.Text = key.ExternalID
	retryAt := now.Add(time.Minute)
	writeResult(&retryAt)
	check(map[string]string{"lot-2": "processing"})

	refused := tenderListSQLAdmission("lot-2", entities.QualificationExcluded)
	approved := tenderListSQLAdmission("lot-10", entities.QualificationAdmitted)
	writeResult(&retryAt, refused, approved)
	check(map[string]string{"lot-2": "processing"})

	pending := tenderListSQLAdmission("lot-2", entities.QualificationReview)
	pending.EvaluationState = entities.QualificationEvaluationPending
	writeResult(nil, pending, approved)
	check(map[string]string{"lot-2": "processing", "lot-10": "new"})

	writeResult(nil, refused, approved)
	check(map[string]string{"lot-10": "new"})
}

func TestTenderListSQLRequiresConfirmedSoftwareAndEligibleNMC(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	ctx, now := t.Context(), tenderListSQLFixedNow()
	settings := tenderListSQLSettings()
	store := storecockroach.New(slog.Default(), db)
	reader := NewTenderReadManager(store, settings)

	for _, tc := range []struct {
		id, price    string
		subject, nmc entities.QualificationVerdict
		reason       entities.QualificationReasonCode
	}{
		{id: "confirmed", price: "1000000", subject: entities.QualificationYes, nmc: entities.QualificationYes},
		{id: "unconfirmed", price: "500", subject: entities.QualificationUnknown, nmc: entities.QualificationYes},
		{id: "other", price: "500", subject: entities.QualificationNo, nmc: entities.QualificationYes},
		{id: "expensive", price: "1000001", subject: entities.QualificationYes, nmc: entities.QualificationNo},
		{id: "unverified-price", price: "500", subject: entities.QualificationYes, nmc: entities.QualificationUnknown},
		{id: "absent", price: "450", subject: entities.QualificationYes,
			nmc: entities.QualificationUnknown, reason: entities.QualificationPriceAbsent},
	} {
		fixture := fixtureSQL("tektorg", "software-gate-"+tc.id, tc.id, "Заказчик", now.Add(time.Hour), tc.price)
		for i := range fixture.Admissions[0].Conditions {
			check := &fixture.Admissions[0].Conditions[i]
			switch check.Code {
			case entities.QualificationSoftware:
				check.Verdict = tc.subject
			case entities.QualificationNMC:
				check.Verdict, check.ReasonCode = tc.nmc, tc.reason
			}
		}
		seedTenderListSQLFixture(t, db, fixture, store, settings)
	}

	query := TenderReadQuery{Text: "software-gate-", Page: 1, PageSize: 50}
	page, err := reader.List(ctx, now, query)
	require.NoError(t, err)
	total, err := reader.Count(ctx, now, query)
	require.NoError(t, err)
	require.Equal(t, int32(2), total)
	listed := make(map[string]TenderNMC, len(page.Items))
	for _, item := range page.Items {
		listed[item.Listings[0].Number] = item.NMC
	}
	require.Len(t, listed, 2)
	require.Contains(t, listed, "software-gate-confirmed")
	require.Contains(t, listed, "software-gate-absent")
	require.Equal(t, "absent", listed["software-gate-absent"].State)
	require.Nil(t, listed["software-gate-absent"].AmountRub)

	_, err = db.ExecContext(ctx, `
		UPDATE procurement_list_unit SET list_software_verdict=NULL,list_nmc_state=NULL
		WHERE source='tektorg' AND external_id LIKE 'software-gate-%'
	`)
	require.NoError(t, err)
	backfill, err := storecockroach.EmbedFS.ReadFile("migrations/000020_backfill_tender_list_subject_nmc.up.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(backfill))
	require.NoError(t, err)

	rechecking := entities.ProcurementKey{Source: "tektorg", ExternalID: "software-gate-absent"}
	_, err = db.ExecContext(ctx, `
		UPDATE procurement_qualification SET admission=NULL,retry_at=$3
		WHERE (source,external_id)=($1,$2)
	`, rechecking.Source, rechecking.ExternalID, now)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderState(ctx, rechecking, settings))

	query.IncludeUnconfirmedSoftware = true
	page, err = reader.List(ctx, now, query)
	require.NoError(t, err)
	total, err = reader.Count(ctx, now, query)
	require.NoError(t, err)
	require.Equal(t, int32(3), total)
	require.Len(t, page.Items, 3)
	var numbers []string
	for _, item := range page.Items {
		number := item.Listings[0].Number
		numbers = append(numbers, number)
		if number == rechecking.ExternalID {
			require.Equal(t, "processing", item.Status)
			require.Equal(t, "absent", item.NMC.State)
			require.Nil(t, item.NMC.AmountRub)
		}
	}
	want := []string{"software-gate-confirmed", "software-gate-unconfirmed", rechecking.ExternalID}
	require.ElementsMatch(t, want, numbers)
	query.IncludeUnconfirmedSoftware = false
	total, err = reader.Count(ctx, now, query)
	require.NoError(t, err)
	require.Equal(t, int32(2), total)
}

func TestTenderListSQLCursorWalkMatchesOneShot(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	manager := NewTenderReadManager(
		storecockroach.New(slog.Default(), db),
		tenderListSQLSettings(),
	)

	for _, test := range tenderListSQLSortCases() {
		t.Run(test.name, func(t *testing.T) {
			oneShot, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
				Sort: test.sort, Page: 1, PageSize: 10_000,
			})
			require.NoError(t, err)

			items := make([]TenderSummary, 0, len(oneShot.Items))
			seenIDs := make(map[string]struct{}, len(oneShot.Items))
			seenTokens := make(map[string]struct{})
			token := ""
			for {
				page, pageErr := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
					Sort: test.sort, Page: 1, PageSize: 2, PageToken: token,
				})
				require.NoError(t, pageErr)
				require.NotEmpty(t, page.Items)
				for _, item := range page.Items {
					_, duplicate := seenIDs[item.ID]
					require.False(t, duplicate, "duplicate tender %s", item.ID)
					seenIDs[item.ID] = struct{}{}
					items = append(items, item)
				}

				if page.NextPageToken != "" {
					require.NotEmpty(
						t, page.NextPageToken, "cursor ended after %d rows", len(items),
					)
					_, repeated := seenTokens[page.NextPageToken]
					require.False(t, repeated, "cursor repeated before the end")
					seenTokens[page.NextPageToken] = struct{}{}
				} else {
					break
				}
				token = page.NextPageToken
			}

			require.Equal(t, oneShot.Items, items)
		})
	}
}

func TestTenderListSQLRejectsMalformedAndForeignPageTokens(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	manager := NewTenderReadManager(
		storecockroach.New(slog.Default(), db),
		tenderListSQLSettings(),
	)

	_, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
		Page: 1, PageSize: 2, PageToken: "not-a-page-token",
	})
	require.ErrorIs(t, err, storage.ErrInvalidPageToken)

	first, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{Page: 1, PageSize: 2})
	require.NoError(t, err)
	require.NotEmpty(t, first.NextPageToken)
	for _, query := range []TenderReadQuery{
		{Sort: TenderSort{Key: "title", Direction: "asc"}, Page: 1, PageSize: 2},
		{Sources: []string{"click"}, Page: 1, PageSize: 2},
	} {
		query.PageToken = first.NextPageToken
		_, err = manager.List(t.Context(), tenderListSQLFixedNow(), query)
		require.ErrorIs(t, err, storage.ErrInvalidPageToken)
	}
}

func TestTenderListSQLMigrationKeepsLegacyProjectionQueryValid(t *testing.T) {
	db := tenderListSQLDatabase(t)
	var count int
	err := db.GetContext(t.Context(), &count, `
		WITH state AS (
			SELECT u.*,p.last_seen FROM procurement_list_unit u
			JOIN procurement p USING(source,external_id)
		), projected AS (
			SELECT state.*,'processing'::STRING AS public_status,NULL::INT8 AS score,
				3::INT8 AS payment_risk,1::INT8 AS effective_vendor_risk,
				NULL::INT8 AS effective_vendor_sort
			FROM state
		), candidates AS (
			SELECT projected.*,0::INT8 AS status_rank,''::STRING AS effective_lot_number,
				0::INT8 AS effective_published_unix_nano
			FROM projected
		)
		SELECT count(*) FROM candidates
		WHERE public_status='processing' AND score IS NULL AND payment_risk=3
		  AND effective_vendor_risk=1 AND effective_vendor_sort IS NULL
		  AND effective_lot_number='' AND effective_published_unix_nano=0 AND status_rank=0
	`)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestTenderListSQLMigrationRollsBackAndReapplies(t *testing.T) {
	db := tenderListSQLDatabase(t)
	down, err := storecockroach.EmbedFS.ReadFile("migrations/000015_procurement_list_queue.down.sql")
	require.NoError(t, err)
	up, err := storecockroach.EmbedFS.ReadFile("migrations/000015_procurement_list_queue.up.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), string(down))
	require.NoError(t, err)

	var pollErrorColumn bool
	require.NoError(t, db.GetContext(t.Context(), &pollErrorColumn, `
		SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema=current_schema() AND table_name='procurement_source_state'
			  AND column_name='last_poll_error')
	`))
	require.True(t, pollErrorColumn, "rolling back 000015 must preserve 000014 poll health")

	_, err = db.ExecContext(t.Context(), string(up))
	require.NoError(t, err)
	var listColumn bool
	require.NoError(t, db.GetContext(t.Context(), &listColumn, `
		SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema=current_schema() AND table_name='procurement_list_unit' AND column_name='list_visible')
	`))
	require.True(t, listColumn)
}

func TestTenderListSQLPublishesChangedSettingsAtomically(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	store := storecockroach.New(slog.Default(), db)
	changed := tenderListSQLSettings()
	changed.QualificationVersion = "qualification-v2"

	needed, err := store.PrepareTenderListProjection(t.Context(), changed, false, false)
	require.NoError(t, err)
	require.False(t, needed, "an existing projection must switch in one transaction")

	manager := NewTenderReadManager(store, tenderListSQLSettings())
	result, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{Page: 1, PageSize: 50})
	require.NoError(t, err)
	require.NotEmpty(t, result.Items)
	for _, item := range result.Items {
		require.Equal(t, "processing", item.Status)
	}
	var row struct {
		Version  string `db:"qualification_version"`
		Prepared bool   `db:"prepared"`
	}
	require.NoError(t, db.GetContext(t.Context(), &row, `
		SELECT qualification_version,prepared FROM procurement_list_projection WHERE singleton
	`))
	require.Equal(t, changed.QualificationVersion, row.Version)
	require.True(t, row.Prepared)
}

func TestTenderListSQLSwitchesMatchingScopeWithAnUnrelatedTenderLocked(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	store := storecockroach.New(slog.Default(), db)
	changed := tenderListSQLSettings()
	changed.MatchingPipeline = "matching-v2"
	scope := matching.Digest(changed.MatchingPipeline, changed.QualificationVersion, "g1")

	// A worker can complete a match in the new scope before the list switches to it.
	next := entities.ProcurementKey{Source: "tektorg", ExternalID: "postpay"}
	var inputVersion string
	require.NoError(t, db.GetContext(t.Context(), &inputVersion, `
		SELECT input_version FROM procurement_qualification WHERE (source,external_id)=($1,$2)
	`, next.Source, next.ExternalID))
	version := matching.Digest(inputVersion, changed.QualificationVersion, "g1", changed.MatchingPipeline)
	_, err := db.ExecContext(t.Context(), `
		UPDATE procurement_match SET scope=$3,version=$4 WHERE (source,external_id,lot)=($1,$2,'')
	`, next.Source, next.ExternalID, scope, version)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderListProjection(t.Context(), next))

	var untouchedFingerprint string
	require.NoError(t, db.GetContext(t.Context(), &untouchedFingerprint, `
		SELECT list_settings_fingerprint FROM procurement_list_unit
		WHERE (source,external_id,lot)=('bidzaar','null-price','')
	`))
	writer, err := db.BeginTxx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = writer.Rollback() })
	_, err = writer.ExecContext(t.Context(), `
		UPDATE procurement SET last_seen=last_seen+INTERVAL '1 second'
		WHERE (source,external_id)=('bidzaar','null-price')
	`)
	require.NoError(t, err)
	_, err = writer.ExecContext(t.Context(), `
		UPDATE procurement_list_unit SET list_settings_fingerprint='writer-in-progress'
		WHERE (source,external_id,lot)=('bidzaar','null-price','')
	`)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	needed, err := store.PrepareTenderListProjection(ctx, changed, false, false)
	require.NoError(t, err, "a matching-only switch must finish while an unrelated tender is locked")
	require.False(t, needed)
	require.NoError(t, writer.Rollback())

	settings, publishedScope, err := store.ReadTenderListSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, changed, settings)
	require.Equal(t, scope, publishedScope)
	var rows []struct {
		ID          string `db:"external_id"`
		PaymentRisk int    `db:"list_payment_risk"`
		Fingerprint string `db:"list_settings_fingerprint"`
	}
	require.NoError(t, db.SelectContext(t.Context(), &rows, `
		SELECT external_id,list_payment_risk,list_settings_fingerprint FROM procurement_list_unit
		WHERE (source,external_id,lot) IN (
			('bidzaar','null-price',''),('tektorg','postpay',''),('tektorg','prepay','')
		) ORDER BY external_id
	`))
	require.Len(t, rows, 3)
	require.Equal(t, untouchedFingerprint, rows[0].Fingerprint)
	require.Equal(t, 2, rows[1].PaymentRisk, "the next scope's completed match becomes current")
	require.Equal(t, 3, rows[2].PaymentRisk, "the old scope's prepayment no longer affects the list")
}

func TestTenderListSQLReadsSourcesDuringPageSave(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	ctx := t.Context()
	store := storecockroach.New(slog.Default(), db)
	completed := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err := db.ExecContext(ctx, `
		INSERT INTO procurement_source_state (source, first_completed, completed_through, last_poll_error)
		VALUES ('clickmarket', true, $1, 'http_503'), ('rts', false, NULL, 'timeout');
	`, completed)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status, last_seen)
		VALUES ('clickmarket', 'held', 'old', '{}'::JSONB, 'closed', now()),
		       ('rts', 'held', 'old', '{}'::JSONB, 'closed', $1)
	`, completed.Add(time.Hour))
	require.NoError(t, err)
	poll, err := store.BeginProcurementPoll(ctx, "clickmarket", entities.ProcurementPollIncremental)
	require.NoError(t, err)

	var schema string
	require.NoError(t, db.GetContext(ctx, &schema, "SELECT current_schema()"))
	applicationName := schema + "_page_writer"
	writerDB := tenderListSQLSession(t, schema, url.Values{"application_name": {applicationName}})
	var setting string
	require.NoError(t, writerDB.GetContext(ctx, &setting, "SELECT current_setting('application_name')"))
	require.Equal(t, applicationName, setting)
	writer := storecockroach.New(slog.Default(), writerDB)
	reader := tenderListSQLSession(t, schema, url.Values{
		"default_transaction_read_only": {"on"},
		"default_transaction_priority":  {"low"},
		"lock_timeout":                  {"300ms"},
	})
	var timeoutMS int
	require.NoError(t, reader.GetContext(ctx, &timeoutMS, "SELECT current_setting('lock_timeout')::INT"))
	require.Equal(t, 300, timeoutMS)

	holder, err := db.BeginTxx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.ExecContext(ctx, "SET TRANSACTION PRIORITY HIGH")
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, `
		UPDATE procurement SET last_seen=last_seen+INTERVAL '1 second'
		WHERE (source,external_id) IN (('clickmarket','held'),('rts','held'))
	`)
	require.NoError(t, err)

	writerCtx, cancelWriter := context.WithTimeout(ctx, 12*time.Second)
	t.Cleanup(cancelWriter)
	done := make(chan error, 1)
	go func() {
		done <- writer.SaveProcurementListPage(writerCtx, poll, entities.ProcurementListObservation{
			NextCursor: "next-page",
			Records: []entities.ProcurementSummary{{
				Key:    entities.ProcurementKey{Source: "clickmarket", ExternalID: "held"},
				Number: "changed",
				Status: entities.ProcurementStatusClosed,
			}},
		})
		close(done)
	}()
	t.Cleanup(func() {
		cancelWriter()
		_ = holder.Rollback()
		<-done
	})
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var running bool
		require.NoError(c, db.GetContext(ctx, &running, `
			SELECT EXISTS (SELECT 1 FROM [SHOW CLUSTER QUERIES]
			WHERE application_name=$1 AND phase='executing' AND query LIKE 'INSERT INTO procurement(%')
		`, applicationName))
		require.True(c, running, "page writer must reach the held procurement row")
	}, 4*time.Second, 20*time.Millisecond)

	readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
	defer cancelRead()
	manager := NewTenderReadManager(storecockroach.New(slog.Default(), reader), tenderListSQLSettings())
	deadlineFrom := "2099-01-01"
	list, err := manager.List(readCtx, tenderListSQLFixedNow(), TenderReadQuery{
		DeadlineFrom: &deadlineFrom,
		Page:         1,
		PageSize:     50,
	})
	require.NoError(t, err, "source state should be readable while the page waits on a procurement row")
	require.Empty(t, list.Items)
	require.Equal(t, completed, list.UpdatedAt)
	clickError, rtsError := "http_503", "timeout"
	require.Equal(t, []TenderSourceStatus{
		{Source: "click", Error: &clickError},
		{Source: "rts", Error: &rtsError},
	}, list.Sources)
	select {
	case writerErr := <-done:
		t.Fatalf("page writer finished before the held row was released: %v", writerErr)
	default:
	}
	require.NoError(t, holder.Rollback())
	require.NoError(t, <-done)
	var cursor, number string
	require.NoError(t, db.GetContext(ctx, &cursor, `
		SELECT next_cursor FROM procurement_source_state WHERE source='clickmarket'
	`))
	require.NoError(t, db.GetContext(ctx, &number, `
		SELECT number FROM procurement WHERE (source,external_id)=('clickmarket','held')
	`))
	require.Equal(t, "next-page", cursor)
	require.Equal(t, "changed", number)
}

func tenderListSQLSession(t *testing.T, schema string, settings url.Values) *sqlx.DB {
	t.Helper()
	dsn, err := url.Parse(os.Getenv("TEST_CRDB_DSN"))
	require.NoError(t, err)
	require.True(t, tenderListSQLDSNAllowed(dsn))
	query := dsn.Query()
	query.Set("options", "-csearch_path="+schema)
	for key, values := range settings {
		query[key] = values
	}
	dsn.RawQuery = query.Encode()
	db, err := sqlx.ConnectContext(t.Context(), "pgx", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestTenderListSQLIgnoresOldScopeCompletionDuringIndexBuild(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	store := storecockroach.New(slog.Default(), db)
	key := entities.ProcurementKey{Source: "tektorg", ExternalID: "prepay"}
	var match struct {
		Version string `db:"version"`
		Scope   string `db:"scope"`
	}
	require.NoError(t, db.GetContext(t.Context(), &match, `
		SELECT version,scope FROM procurement_match WHERE (source,external_id,lot)=($1,$2,'')
	`, key.Source, key.ExternalID))
	leaseUntil := time.Now().Add(time.Minute)
	_, err := db.ExecContext(t.Context(), `
		UPDATE procurement_match_work SET done=false,reason='',token='old-scope',lease_until=$3
		WHERE (source,external_id,lot,unit)=($1,$2,'','')
	`, key.Source, key.ExternalID, leaseUntil)
	require.NoError(t, err)
	require.NoError(t, store.BeginIndex(t.Context(), tenderListSQLSettings().Index, "next", leaseUntil))

	output := mustJSON(t, matching.RequirementSet{Complete: true, LotFacts: []matching.Fact{{
		Target: "lot", Field: "payment", Value: "Предоплата 5 дней",
	}}})
	require.NoError(t, store.CompleteMatch(t.Context(), entities.MatchClaim{
		MatchKey: entities.MatchKey{ProcurementKey: key, Version: match.Version, Scope: match.Scope},
		Token:    "old-scope", Until: leaseUntil,
	}, json.RawMessage(output), nil))

	var row struct {
		PaymentRisk int             `db:"list_payment_risk"`
		Vendors     json.RawMessage `db:"list_vendors"`
		Score       *int            `db:"list_score"`
	}
	require.NoError(t, db.GetContext(t.Context(), &row, `
		SELECT list_payment_risk,to_jsonb(list_vendors) AS list_vendors,list_score FROM procurement_list_unit
		WHERE (source,external_id,lot)=($1,$2,'')
	`, key.Source, key.ExternalID))
	require.Equal(t, 3, row.PaymentRisk)
	require.JSONEq(t, `[]`, string(row.Vendors))
	require.Equal(t, intPtr(1), row.Score, "only the contract-format score remains current")
}

func TestTenderListSQLUsesCurrentCatalogVendorForStoredProductIDs(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	store := storecockroach.New(slog.Default(), db)
	manager := NewTenderReadManager(
		store,
		tenderListSQLSettings(),
	)

	before, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
		Vendors: []string{"kaspersky"}, Page: 1, PageSize: 50,
	})
	require.NoError(t, err)
	require.Len(t, before.Items, 1)

	_, err = db.ExecContext(t.Context(), `
		UPDATE catalog_products SET vendor_slug='changed-vendor' WHERE vendor_slug='kaspersky'
	`)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderState(t.Context(), entities.ProcurementKey{
		Source: "tektorg", ExternalID: "prepay",
	}, tenderListSQLSettings()))
	after, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
		Vendors: []string{"kaspersky"}, Page: 1, PageSize: 50,
	})
	require.NoError(t, err)
	require.Empty(t, after.Items)
	other, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
		Vendors: []string{"other"}, Page: 1, PageSize: 50,
	})
	require.NoError(t, err)
	require.NotEmpty(t, other.Items)
	_, err = db.ExecContext(t.Context(), `
		UPDATE catalog_products SET vendor_slug='' WHERE vendor_slug='changed-vendor'
	`)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderState(t.Context(), entities.ProcurementKey{
		Source: "tektorg", ExternalID: "prepay",
	}, tenderListSQLSettings()))
	withoutEmpty, err := manager.List(t.Context(), tenderListSQLFixedNow(), TenderReadQuery{
		Vendors: []string{"other"}, Page: 1, PageSize: 50,
	})
	require.NoError(t, err)
	require.Less(t, len(withoutEmpty.Items), len(other.Items))
}

func tenderListSQLDatabase(t *testing.T) *sqlx.DB {
	t.Helper()
	dsn := os.Getenv("TEST_CRDB_DSN")
	if dsn == "" {
		t.Skip("set TEST_CRDB_DSN to the local qa_audit_1127 CockroachDB")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	require.True(t, tenderListSQLDSNAllowed(parsed), "refusing non-local or non-QA database %q", parsed.Redacted())

	admin, err := sqlx.ConnectContext(t.Context(), "pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })

	random := make([]byte, 6)
	_, err = rand.Read(random)
	require.NoError(t, err)
	schema := "qa_keyset_parity_" + hex.EncodeToString(random)
	_, err = admin.ExecContext(t.Context(), `CREATE SCHEMA "`+schema+`"`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP SCHEMA "`+schema+`" CASCADE`)
	})

	query := parsed.Query()
	query.Set("options", "-csearch_path="+schema)
	parsed.RawQuery = query.Encode()
	migrationDB, err := sqlx.ConnectContext(t.Context(), "pgx", parsed.String())
	require.NoError(t, err)
	require.NoError(t, pkgcockroach.Migrate(
		storecockroach.EmbedFS,
		migrationDB.DB,
		"migrations",
		"qa_audit_1127",
	))
	db, err := sqlx.ConnectContext(t.Context(), "pgx", parsed.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func tenderListSQLDSNAllowed(parsed *url.URL) bool {
	return (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost") &&
		strings.TrimPrefix(parsed.Path, "/") == "qa_audit_1127"
}

func tenderListSQLQueries() []struct {
	name  string
	query TenderReadQuery
} {

	from := "2026-11-28"
	to := "2026-11-28"
	minNMC, maxNMC := 200.0, 900.0
	queries := []struct {
		name  string
		query TenderReadQuery
	}{
		{"default", TenderReadQuery{Page: 1, PageSize: 50}},
		{"page-size-1-first", TenderReadQuery{Page: 1, PageSize: 1}},
		{"page-size-1-second", TenderReadQuery{Page: 2, PageSize: 1}},
		{"page-size-50", TenderReadQuery{Page: 1, PageSize: 50}},
		{"page-size-10000", TenderReadQuery{Page: 1, PageSize: 10_000}},
		{"page-out-of-range", TenderReadQuery{Page: 10_000, PageSize: 1}},
		{"text-ru-yo-number", TenderReadQuery{Text: "ёлка 10", Page: 1, PageSize: 50}},
		{"source-alias", TenderReadQuery{Sources: []string{"click"}, Page: 1, PageSize: 50}},
		{"status-processing", TenderReadQuery{Statuses: []string{"processing"}, Page: 1, PageSize: 50}},
		{"score-none", TenderReadQuery{Scores: []string{"none"}, Page: 1, PageSize: 50}},
		{"score-union", TenderReadQuery{Scores: []string{"1", "2", "none"}, Page: 1, PageSize: 50}},
		{"vendor", TenderReadQuery{Vendors: []string{"kaspersky"}, Page: 1, PageSize: 50}},
		{"deadline-moscow-date", TenderReadQuery{DeadlineFrom: &from, DeadlineTo: &to, Page: 1, PageSize: 50}},
		{"nmc-bounds", TenderReadQuery{NMCMin: &minNMC, NMCMax: &maxNMC, Page: 1, PageSize: 50}},
		{"combined", TenderReadQuery{Text: "закупка", Sources: []string{"tektorg"},
			Statuses: []string{"new"}, Scores: []string{"1", "2"}, NMCMin: &minNMC, NMCMax: &maxNMC,
			Page: 1, PageSize: 2}},
		{"archive-default", TenderReadQuery{Page: 1, PageSize: 50}},
		{"archive-included", TenderReadQuery{IncludeArchived: true, Page: 1, PageSize: 50}},
	}
	for _, test := range tenderListSQLSortCases()[1:] {
		queries = append(queries, struct {
			name  string
			query TenderReadQuery
		}{test.name, TenderReadQuery{Sort: test.sort, Page: 1, PageSize: 10_000}})
	}
	return queries
}

func tenderListSQLSortCases() []tenderListSQLSortCase {
	result := []tenderListSQLSortCase{{name: "default"}}
	for _, key := range []string{
		"score", "deadline", "nmc", "offer", "published", "title", "vendor", "customer", "source", "status",
	} {
		for _, direction := range []string{"asc", "desc"} {
			result = append(result, tenderListSQLSortCase{
				name: key + ":" + direction,
				sort: TenderSort{Key: key, Direction: direction},
			})
		}
	}
	return result
}

func seedTenderListSQLFixtures(t *testing.T, db *sqlx.DB) {
	t.Helper()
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
	now := tenderListSQLFixedNow()
	fixtures := []tenderListSQLFixture{
		fixtureSQL("tektorg", "tie-2", "Закупка Елка 2", "Заказчик 2", now.Add(12*time.Hour), "900"),
		fixtureSQL("tektorg", "tie-10", "Закупка Ёлка 10", "Заказчик 10", now.Add(12*time.Hour), "900"),
		fixtureSQL("clickmarket", "click-1", "Закупка Click", "Альфа", now.Add(3*time.Hour), "250"),
		fixtureSQL(
			"clickmarket", "reserve-short", "Закупка порог 3 часа", "Альфа",
			now.Add(3*time.Hour-time.Nanosecond), "251",
		),
		fixtureSQL("bidzaar", "null-price", "Закупка без НМЦ", "Бета", now.Add(4*time.Hour), ""),
		fixtureSQL("roseltorg", "latin", "Shared software 3", "Customer", now.Add(27*time.Hour), "300"),
		fixtureSQL(
			"clickmarket", "source-tie", "Одинаковая закупка", "Одинаковый заказчик",
			now.Add(16*time.Hour), "650",
		),
		fixtureSQL(
			"tektorg", "source-tie", "Одинаковая закупка", "Одинаковый заказчик",
			now.Add(16*time.Hour), "650",
		),
		fixtureSQL("fabrikant", "archive-edge", "Архив ровно 30 дней", "Гамма", now.Add(-30*24*time.Hour), "400"),
		fixtureSQL(
			"fabrikant", "archive-inside", "Не архив на границе", "Гамма",
			now.Add(-30*24*time.Hour+time.Nanosecond), "401",
		),
		fixtureSQL("sberb2b", "expired", "Истёкшая подача", "Дельта", now.Add(-time.Second), "500"),
		fixtureSQL("mosreg", "unknown-status", "Неизвестный статус", "Еpsilon", now.Add(48*time.Hour), "600"),
	}
	for i := range fixtures {
		switch fixtures[i].ExternalID {
		case "null-price":
			fixtures[i].Admissions = []entities.QualificationAdmission{
				tenderListSQLAdmission("", entities.QualificationReview),
			}
		case "unknown-status":
			fixtures[i].Status = entities.ProcurementStatusUnknown
		}
	}

	pending := fixtureSQL("tektorg", "pending", "Закупка в обработке", "Жета", now.Add(5*time.Hour), "700")
	pending.Pending, pending.Admissions = true, nil
	fixtures = append(fixtures, pending)

	excluded := fixtureSQL("tektorg", "excluded", "Скрытый отказ", "Зета", now.Add(6*time.Hour), "800")
	excluded.Admissions = []entities.QualificationAdmission{
		tenderListSQLAdmission("", entities.QualificationExcluded),
	}
	fixtures = append(fixtures, excluded)

	multi := fixtureSQL("tektorg", "multi", "Общая закупка", "Иота", now.Add(18*time.Hour), "1000")
	multi.SeparateLots = true
	lot2, lot10 := "200", "100"
	multi.Lots = []entities.ProcurementLot{
		{ID: "lot-2", Number: "2", Subject: "Лот Елка 2", Price: &lot2},
		{ID: "lot-10", Number: "10", Subject: "Лот Ёлка 10", Price: &lot10},
	}
	multi.Admissions = []entities.QualificationAdmission{
		tenderListSQLAdmission("lot-2", entities.QualificationAdmitted),
		tenderListSQLAdmission("lot-10", entities.QualificationReview),
	}
	multi.TechSpecLots = []string{"lot-10"}
	fixtures = append(fixtures, multi)

	multiTie := fixtureSQL("tektorg", "multi-tie", "Одинаковые лоты", "Иота", now.Add(19*time.Hour), "1000")
	multiTie.SeparateLots = true
	tiePrice := "150"
	multiTie.Lots = []entities.ProcurementLot{
		{ID: "tie-2", Number: "2", Subject: "Одинаковый лот", Price: &tiePrice},
		{ID: "tie-10", Number: "10", Subject: "Одинаковый лот", Price: &tiePrice},
	}
	multiTie.Admissions = []entities.QualificationAdmission{
		tenderListSQLAdmission("tie-2", entities.QualificationAdmitted),
		tenderListSQLAdmission("tie-10", entities.QualificationAdmitted),
	}
	fixtures = append(fixtures, multiTie)

	prepay := fixtureSQL("tektorg", "prepay", "Закупка предоплата", "Каппа", now.Add(20*time.Hour), "850")
	prepay.ContractFormat = "by_invoice"
	prepay.Matches = map[string]tenderListSQLMatch{"": {
		Payment: "Предоплата 5 дней", Vendor: "kaspersky", Total: "800.00", Ready: true,
	}}
	fixtures = append(fixtures, prepay)

	postpay := fixtureSQL("tektorg", "postpay", "Закупка постоплата", "Лямбда", now.Add(20*time.Hour), "850")
	postpay.ContractFormat = "customer_template"
	postpay.Matches = map[string]tenderListSQLMatch{"": {
		Payment: "Постоплата 14 дней", Vendor: "unknown_vendor", Total: "820.00", Ready: true,
	}}
	fixtures = append(fixtures, postpay)

	unready := fixtureSQL("tektorg", "unready", "Закупка без доступного КП", "Мю", now.Add(20*time.Hour), "850")
	unready.Matches = map[string]tenderListSQLMatch{"": {Payment: "Постоплата 5 дней", Ready: false}}
	fixtures = append(fixtures, unready)

	closed := fixtureSQL("tektorg", "closed", "Закрытая", "Ню", now.Add(24*time.Hour), "900")
	closed.Status = entities.ProcurementStatusClosed
	fixtures = append(fixtures, closed)

	for _, fixture := range fixtures {
		seedTenderListSQLFixture(t, db, fixture, store, settings)
	}
	require.NoError(t, store.CompleteTenderListProjection(t.Context(), settings))
}

func tenderListSQLSettings() entities.ProcurementFixtureSettings {
	return entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1", Index: "catalog", MatchingPipeline: "matching-v1",
	}
}

func fixtureSQL(
	source, externalID, title, customer string,
	deadline time.Time,
	price string,
) tenderListSQLFixture {

	published := deadline.Add(-24 * time.Hour)
	fixture := tenderListSQLFixture{
		Source: source, ExternalID: externalID, Title: title, Customer: customer,
		Deadline: deadline, Published: published, Currency: "RUB", ContractFormat: "unknown",
		Status: entities.ProcurementStatusOpen,
		Admissions: []entities.QualificationAdmission{
			tenderListSQLAdmission("", entities.QualificationAdmitted),
		},
	}
	if price != "" {
		fixture.Price = &price
	}
	return fixture
}

func tenderListSQLAdmission(lot string, state entities.QualificationState) entities.QualificationAdmission {
	conditions := []entities.QualificationCheck{
		{Code: entities.QualificationSoftware, Verdict: entities.QualificationYes, Note: "ПО"},
		{Code: entities.QualificationNMC, Verdict: entities.QualificationYes, Note: "НМЦ"},
		{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes, Note: "КП"},
		{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, Note: "МСП"},
	}
	if state == entities.QualificationReview {
		conditions[2].Verdict = entities.QualificationUnknown
	}
	return entities.QualificationAdmission{
		LotID: lot, State: state, Reason: "saved " + string(state), Conditions: conditions,
		EvaluationState: entities.QualificationEvaluationCurrent,
	}
}

func seedTenderListSQLFixture(
	t *testing.T,
	db *sqlx.DB,
	fixture tenderListSQLFixture,
	store *storecockroach.Storage,
	settings entities.ProcurementFixtureSettings,
) {

	t.Helper()
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key:    entities.ProcurementKey{Source: fixture.Source, ExternalID: fixture.ExternalID},
			Number: fixture.ExternalID, URL: "https://example.test/" + fixture.ExternalID,
			Title: fixture.Title, Status: fixture.Status, PublishedAt: &fixture.Published,
			Deadline: &fixture.Deadline, InitialPrice: fixture.Price, CustomerName: fixture.Customer,
		},
		Currency: fixture.Currency, Lots: fixture.Lots,
	}
	card.Properties = map[string]string{}
	if fixture.SeparateLots {
		card.Properties["Порядок подачи предложений"] = "По отдельным лотам"
	}
	switch fixture.ContractFormat {
	case "by_invoice":
		card.Properties["Оплата"] = "по счёту"
	case "supplier_template":
		card.Properties["Договор"] = "наш шаблон поставщика"
	case "customer_template":
		card.Properties["Заказчик"] = "договор по шаблону покупателя"
	}
	read := map[string]any{
		"card": card, "contractFormat": fixture.ContractFormat,
		"separateLots": fixture.SeparateLots, "techSpecLots": fixture.TechSpecLots,
	}
	summary := mustJSON(t, card.ProcurementSummary)
	snapshot := mustJSON(t, map[string]any{"observed": card.ProcurementSummary,
		"fingerprint": card.ProcurementSummary, "read": read})
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO procurement(
			source, external_id, number, summary, last_seen, status, card_hash,
			qualification_summary, analysis_pending
		) VALUES ($1,$2,$3,$4::JSONB,$5,$6,'card-v1',$7::JSONB,$8)
	`, fixture.Source, fixture.ExternalID, fixture.ExternalID, summary,
		fixture.Published.Add(time.Minute), fixture.Status, snapshot, fixture.Pending)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO procurement_card_version(source,external_id,hash,card)
		VALUES($1,$2,'card-v1',$3::JSONB)
	`, fixture.Source, fixture.ExternalID, mustJSON(t, card))
	require.NoError(t, err)

	inputVersion := ""
	if !fixture.Pending {
		input, _, readErr := store.ReadQualification(
			t.Context(), entities.ProcurementKey{Source: fixture.Source, ExternalID: fixture.ExternalID},
			settings.QualificationVersion,
		)
		require.NoError(t, readErr)
		inputVersion = input.Version
		_, err = db.ExecContext(t.Context(), `
			INSERT INTO procurement_qualification(
				source, external_id, input_version, pipeline_version, admission
			) VALUES ($1,$2,$3,$4,$5::JSONB)
		`, fixture.Source, fixture.ExternalID, inputVersion, settings.QualificationVersion,
			mustJSON(t, fixture.Admissions))
		require.NoError(t, err)
	}
	for lot, match := range fixture.Matches {
		seedTenderListSQLMatch(t, db, fixture, lot, match, settings, inputVersion)
	}
	require.NoError(t, store.RebuildTenderState(
		t.Context(), entities.ProcurementKey{Source: fixture.Source, ExternalID: fixture.ExternalID},
		settings,
	))
	_, err = db.ExecContext(t.Context(), `
		UPDATE procurement SET analysis_pending=$3,
			qualification_summary=qualification_summary || jsonb_build_object(
				'read',(qualification_summary->'read') || jsonb_build_object('techSpecLots',$4::JSONB)
			)
		WHERE (source,external_id)=($1,$2)
	`, fixture.Source, fixture.ExternalID, fixture.Pending, mustJSON(t, fixture.TechSpecLots))
	require.NoError(t, err)
	if len(fixture.TechSpecLots) > 0 {
		_, err = db.ExecContext(t.Context(), `
			UPDATE procurement_list_unit SET has_tech_spec=true
			WHERE (source,external_id)=($1,$2) AND lot=ANY($3::STRING[])
		`, fixture.Source, fixture.ExternalID, fixture.TechSpecLots)
		require.NoError(t, err)
	}
}

func seedTenderListSQLMatch(
	t *testing.T,
	db *sqlx.DB,
	fixture tenderListSQLFixture,
	lot string,
	match tenderListSQLMatch,
	settings entities.ProcurementFixtureSettings,
	inputVersion string,
) {

	t.Helper()
	version := matching.Digest(inputVersion, settings.QualificationVersion, "g1", settings.MatchingPipeline)
	scope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, "g1")
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO procurement_match(source,external_id,lot,version,scope) VALUES($1,$2,$3,$4,$5)
	`, fixture.Source, fixture.ExternalID, lot, version, scope)
	require.NoError(t, err)

	facts := []matching.Fact{}
	if match.Payment != "" {
		facts = append(facts, matching.Fact{Target: "lot", Field: "payment", Value: match.Payment})
	}
	requirements := matching.RequirementSet{Complete: true, LotFacts: facts}
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO procurement_match_work(
			source,external_id,lot,unit,input,output,reason,done
		) VALUES($1,$2,$3,'','{}'::JSONB,$4::JSONB,'',$5)
	`, fixture.Source, fixture.ExternalID, lot, mustJSON(t, requirements), match.Ready)
	require.NoError(t, err)
	if !match.Ready {
		return
	}

	productID := int64(1000 + len(fixture.ExternalID)*31 + len(lot))
	for {
		result, insertErr := db.ExecContext(t.Context(), `
			INSERT INTO catalog_products(product_id,vendor_slug,sku,name,price,has_vat)
			VALUES($1,$2,$3,$4,100,true) ON CONFLICT(product_id) DO NOTHING
		`, productID, match.Vendor, "SKU-"+fixture.ExternalID, fixture.Title)
		require.NoError(t, insertErr)
		affected, rowsErr := result.RowsAffected()
		require.NoError(t, rowsErr)
		if affected > 0 {
			break
		}
		productID++
	}
	price := "100"
	hasVAT := true
	line := matching.LineMatch{State: "matched", Quote: &matching.Quote{
		Total: match.Total,
		Components: []matching.Component{{
			ProductID: productID, SKU: "SKU-" + fixture.ExternalID, Name: fixture.Title,
			Quantity: 1, Price: &price, HasVAT: &hasVAT,
		}},
	}}
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO procurement_match_work(
			source,external_id,lot,unit,input,output,reason,done
		) VALUES($1,$2,$3,'row-1','{}'::JSONB,$4::JSONB,'',true)
	`, fixture.Source, fixture.ExternalID, lot, mustJSON(t, line))
	require.NoError(t, err)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}

func TestTenderListSQLAcceptanceDSNGuard(t *testing.T) {
	for _, dsn := range []string{
		"postgresql://root@example.com/qa_audit_1127?sslmode=disable",
		"postgresql://root@127.0.0.1:32780/other?sslmode=disable",
	} {
		parsed, err := url.Parse(dsn)
		require.NoError(t, err)
		require.False(t, tenderListSQLDSNAllowed(parsed))
	}
	allowed, err := url.Parse("postgresql://root@localhost:32780/qa_audit_1127?sslmode=disable")
	require.NoError(t, err)
	require.True(t, tenderListSQLDSNAllowed(allowed))
}
