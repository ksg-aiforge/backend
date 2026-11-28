package cockroach

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/listing"
	procurementmatching "git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const (
	tenderListStatusProcessing = "processing"
	tenderListStatusNew        = "new"
	tenderListNMCKnown         = "known"
	tenderListPaymentPrepay    = "prepay"
	tenderListPaymentPostpay   = "postpay"
	tenderListContractInvoice  = "by_invoice"
	tenderListVendorOther      = "other"
	tenderListVendorKaspersky  = "kaspersky"
)

type tenderListUnit struct {
	Lot            string
	PublicSource   string
	Number         string
	Title          string
	Customer       string
	PublishedNano  *int64
	DeadlineNano   int64
	NMC            *float64
	LotNumber      *string
	SearchText     string
	SourceSort     []byte
	TitleSort      []byte
	CustomerSort   []byte
	ContractFormat string
	HasTechSpec    *bool
}

type tenderListProjectionInput struct {
	ProcurementStatus    string
	AnalysisPending      bool
	QualificationPresent bool
	QualificationCurrent bool
	AdmissionState       string
	EvaluationState      string
	NMC                  *float64
	PaymentKind          string
	PaymentDays          *int
	MatchCurrent         bool
	Vendors              []string
	ContractFormat       string
	HasTechSpec          *bool
}

type tenderListProjection struct {
	Visible      bool
	PublicStatus string
	Score        *int
	QueueScore   int
	QueueNMC     float64
	PaymentRisk  int
	VendorRisk   int
	VendorSort   *int
	Vendors      []string
	StatusRank   int
}

//nolint:gocognit // One projection function keeps the persisted queue tuple internally consistent.
func projectTenderListUnit(input tenderListProjectionInput) tenderListProjection {
	result := tenderListProjection{
		QueueScore:  1,
		QueueNMC:    1,
		PaymentRisk: 3,
		VendorRisk:  1,
		Vendors:     []string{},
	}
	if input.NMC != nil {
		result.QueueNMC = -*input.NMC
	}
	procedurePending := input.AnalysisPending || !input.QualificationPresent || !input.QualificationCurrent ||
		input.AdmissionState == ""
	processing := procedurePending || input.EvaluationState == string(entities.QualificationEvaluationPending)
	if processing {
		result.PublicStatus = tenderListStatusProcessing
		result.StatusRank = 0
	} else {
		result.PublicStatus = tenderListStatusNew
		result.StatusRank = 1
	}
	// Old state until there is a new one: a lot that was excluded stays hidden while its result is
	// recomputed, and a lot without any state yet is shown as processing.
	result.Visible = (input.ProcurementStatus == string(entities.ProcurementStatusOpen) ||
		input.ProcurementStatus == string(entities.ProcurementStatusUnknown)) &&
		input.AdmissionState != string(entities.QualificationExcluded)
	if procedurePending {
		return result
	}
	if input.MatchCurrent {
		switch {
		case input.PaymentKind == tenderListPaymentPrepay:
			result.PaymentRisk = 0
		case input.PaymentKind == tenderListPaymentPostpay && input.PaymentDays != nil && *input.PaymentDays <= 7:
			result.PaymentRisk = 1
		case input.PaymentKind == tenderListPaymentPostpay && input.PaymentDays != nil:
			result.PaymentRisk = 2
		}
		result.Vendors = sortedClone(input.Vendors)
		if len(result.Vendors) > 0 {
			rank := tenderVendorSortRank(result.Vendors[0])
			result.VendorSort = &rank
			if !slices.Contains(result.Vendors, tenderListVendorOther) {
				result.VendorRisk = 0
			}
		}
	}
	if processing || input.AdmissionState != string(entities.QualificationAdmitted) {
		return result
	}
	listScore := 0
	if input.ContractFormat == tenderListContractInvoice {
		listScore++
	}
	if input.HasTechSpec != nil && !*input.HasTechSpec {
		listScore++
	}
	if input.MatchCurrent && input.PaymentKind == tenderListPaymentPrepay {
		listScore++
	}
	result.Score = &listScore
	result.QueueScore = -listScore
	return result
}

func tenderVendorSortRank(vendor string) int {
	switch vendor {
	case "basalt_spo":
		return 0
	case "cyberprotect":
		return 2
	case "cryptopro":
		return 3
	case "redsoft":
		return 4
	case "yandex":
		return 5
	case "astra_rusbitech":
		return 6
	case "contentai":
		return 7
	case "drweb":
		return 8
	case tenderListVendorKaspersky:
		return 9
	case "positive_technologies":
		return 10
	case "pro32":
		return 11
	case "usergate":
		return 12
	default:
		return 1
	}
}

func tenderListKnownVendor(value string) bool {
	switch value {
	case "astra_rusbitech", "basalt_spo", "contentai", "cryptopro", "cyberprotect", "drweb",
		tenderListVendorKaspersky,
		tenderListVendorOther, "positive_technologies", "pro32", "redsoft", "usergate", "yandex":

		return true
	default:
		return false
	}
}

type tenderListProjectionSettings struct {
	Fingerprint          string `db:"fingerprint"`
	QualificationVersion string `db:"qualification_version"`
	Index                string `db:"index_name"`
	MatchingPipeline     string `db:"matching_pipeline"`
	MatchingScope        string `db:"matching_scope"`
	Prepared             bool   `db:"prepared"`
}

func tenderListSettingsFingerprint(qualificationVersion, matchingScope string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(qualificationVersion+"\x00"+matchingScope)))
}

func (s *Storage) ReadTenderListSettings(
	ctx context.Context,
) (entities.ProcurementFixtureSettings, string, error) {

	var row tenderListProjectionSettings
	err := s.connection(ctx).GetContext(ctx, &row, `
		SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
		FROM procurement_list_projection WHERE singleton AND prepared
	`)
	if errors.Is(err, sql.ErrNoRows) {
		return entities.ProcurementFixtureSettings{}, "", storage.ErrTenderListNotPrepared
	}
	if err != nil {
		return entities.ProcurementFixtureSettings{}, "", fmt.Errorf("reading tender list settings: %w", err)
	}
	return entities.ProcurementFixtureSettings{
		QualificationVersion: row.QualificationVersion,
		Index:                row.Index,
		MatchingPipeline:     row.MatchingPipeline,
	}, row.MatchingScope, nil
}

//nolint:gocognit // Preparation covers no-op, atomic settings switch, and first bounded rebuild paths.
func (s *Storage) PrepareTenderListProjection(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	force bool,
	forceBatch bool,
) (bool, error) {

	if settings.QualificationVersion == "" {
		return false, errors.New("qualification pipeline version is required")
	}
	needed := false
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		generation := ""
		var err error
		if settings.Index != "" {
			generation, err = s.IndexGeneration(ctx, settings.Index)
			if err != nil {
				return fmt.Errorf("reading tender list catalog generation: %w", err)
			}
		}
		scope := ""
		if generation != "" && settings.MatchingPipeline != "" {
			scope = procurementmatching.Digest(
				settings.MatchingPipeline, settings.QualificationVersion, generation,
			)
		}
		fingerprint := tenderListSettingsFingerprint(settings.QualificationVersion, scope)
		var current tenderListProjectionSettings
		err = s.connection(ctx).GetContext(ctx, &current, `
			SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
			FROM procurement_list_projection WHERE singleton FOR UPDATE
		`)
		if !force && !forceBatch && err == nil && current.Prepared && current.Fingerprint == fingerprint &&
			current.QualificationVersion == settings.QualificationVersion && current.Index == settings.Index &&
			current.MatchingPipeline == settings.MatchingPipeline && current.MatchingScope == scope {

			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("locking tender list projection settings: %w", err)
		}
		desired := tenderListProjectionSettings{
			Fingerprint: fingerprint, QualificationVersion: settings.QualificationVersion,
			Index: settings.Index, MatchingPipeline: settings.MatchingPipeline, MatchingScope: scope, Prepared: true,
		}
		if !forceBatch && err == nil && current.Prepared {
			if refreshErr := s.refreshTenderListProjectionForSettings(ctx, current, desired, force); refreshErr != nil {
				return refreshErr
			}
			_, updateErr := s.connection(ctx).ExecContext(ctx, `
				UPDATE procurement_list_projection SET fingerprint=$1,qualification_version=$2,index_name=$3,
					matching_pipeline=$4,matching_scope=$5,prepared=true,updated_at=now()
				WHERE singleton
			`, fingerprint, settings.QualificationVersion, settings.Index, settings.MatchingPipeline, scope)
			if updateErr != nil {
				return fmt.Errorf("publishing tender list projection settings: %w", updateErr)
			}
			return nil
		}
		needed = true
		_, err = s.connection(ctx).ExecContext(ctx, `
			UPSERT INTO procurement_list_projection (
				singleton,fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared,updated_at
			) VALUES (true,$1,$2,$3,$4,$5,false,now())
		`, fingerprint, settings.QualificationVersion, settings.Index, settings.MatchingPipeline, scope)
		if err != nil {
			return fmt.Errorf("preparing tender list projection settings: %w", err)
		}
		if _, err = s.connection(ctx).ExecContext(ctx, `
			UPDATE procurement_list_unit u SET list_visible=false
			WHERE EXISTS (SELECT 1 FROM procurement p
				WHERE (p.source,p.external_id)=(u.source,u.external_id)
				  AND p.status NOT IN ('open','unknown'))
		`); err != nil {
			return fmt.Errorf("hiding terminal tender list units: %w", err)
		}
		return nil
	})
	return needed, err
}

func (s *Storage) refreshTenderListProjectionForSettings(
	ctx context.Context,
	current, desired tenderListProjectionSettings,
	force bool,
) error {

	var matchingScopes []string
	if !force && current.QualificationVersion == desired.QualificationVersion {
		if current.MatchingScope == desired.MatchingScope {
			return nil
		}
		// Only lots in either scope can gain or lose match data.
		matchingScopes = []string{current.MatchingScope, desired.MatchingScope}
	}
	return s.refreshTenderListProjectionRows(ctx, desired, nil, matchingScopes)
}

func (s *Storage) CompleteTenderListProjection(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		var current tenderListProjectionSettings
		if err := s.connection(ctx).GetContext(ctx, &current, `
			SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
			FROM procurement_list_projection WHERE singleton FOR UPDATE
		`); err != nil {
			return fmt.Errorf("locking prepared tender list settings: %w", err)
		}
		if current.QualificationVersion != settings.QualificationVersion || current.Index != settings.Index ||
			current.MatchingPipeline != settings.MatchingPipeline {

			return errors.New("tender list projection settings changed during preparation")
		}
		var invalid bool
		if err := s.connection(ctx).GetContext(ctx, &invalid, `
			SELECT EXISTS (
				SELECT 1 FROM procurement_list_unit u JOIN procurement p USING(source,external_id)
				WHERE p.status IN ('open','unknown') AND u.list_settings_fingerprint<>$1
			) OR EXISTS (
				SELECT 1 FROM procurement p WHERE p.status IN ('open','unknown')
				  AND coalesce(p.summary->>'deadline','')<>''
				  AND NOT EXISTS (SELECT 1 FROM procurement_list_unit u
					WHERE (u.source,u.external_id)=(p.source,p.external_id))
			)
		`, current.Fingerprint); err != nil {
			return fmt.Errorf("validating tender list projection: %w", err)
		}
		if invalid {
			return errors.New("tender list projection preparation is incomplete")
		}
		if _, err := s.connection(ctx).ExecContext(ctx, `
			UPDATE procurement_list_projection SET prepared=true,updated_at=now()
			WHERE singleton AND fingerprint=$1
		`, current.Fingerprint); err != nil {
			return fmt.Errorf("completing tender list projection: %w", err)
		}
		return nil
	})
}

// RebuildTenderListProjection updates only list scalars already owned by the
// event-maintained procurement, qualification, matching, and catalog state.
func (s *Storage) RebuildTenderListProjection(ctx context.Context, key entities.ProcurementKey) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
		var present bool
		err := s.connection(ctx).GetContext(ctx, &present, `
			SELECT true FROM procurement
			WHERE (source,external_id)=($1,$2) AND status IN ('open','unknown') FOR UPDATE
		`, key.Source, key.ExternalID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("locking tender list projection: %w", err)
		}
		return s.refreshTenderListProjection(ctx, key)
	})
}

func normalizeTenderListVendors(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !tenderListKnownVendor(value) {
			value = tenderListVendorOther
		}
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	slices.Sort(result)
	return result
}

type tenderListProjectionRow struct {
	Source               string          `db:"source"`
	ExternalID           string          `db:"external_id"`
	Lot                  string          `db:"lot"`
	ProcurementStatus    string          `db:"procurement_status"`
	AnalysisPending      bool            `db:"analysis_pending"`
	QualificationPresent bool            `db:"qualification_present"`
	QualificationCurrent bool            `db:"qualification_current"`
	AdmissionState       string          `db:"admission_state"`
	EvaluationState      string          `db:"evaluation_state"`
	NMC                  *float64        `db:"nmc"`
	PaymentKind          string          `db:"payment_kind"`
	PaymentDays          *int            `db:"payment_days"`
	MatchCurrent         bool            `db:"match_current"`
	VendorsJSON          json.RawMessage `db:"list_vendors"`
	ContractFormat       string          `db:"contract_format"`
	HasTechSpec          *bool           `db:"has_tech_spec"`
	PublishedNano        *int64          `db:"published_unix_nano"`
	LastSeen             time.Time       `db:"last_seen"`
	LotNumber            *string         `db:"lot_number"`
}

func (s *Storage) refreshTenderListProjection(ctx context.Context, key entities.ProcurementKey) error {
	var settings tenderListProjectionSettings
	err := s.connection(ctx).GetContext(ctx, &settings, `
		SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
		FROM procurement_list_projection WHERE singleton
	`)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.connection(ctx).ExecContext(ctx, `
			UPDATE procurement_list_unit SET list_visible=false,list_settings_fingerprint=''
			WHERE (source,external_id)=($1,$2)
		`, key.Source, key.ExternalID)
		return err
	}
	if err != nil {
		return fmt.Errorf("reading tender list projection settings: %w", err)
	}
	if err = s.refreshTenderListProjectionRows(ctx, settings, &key, nil); err != nil {
		return err
	}
	return s.refreshTenderProductState(ctx, settings, key)
}

func (s *Storage) refreshTenderListProjectionRows(
	ctx context.Context,
	settings tenderListProjectionSettings,
	key *entities.ProcurementKey,
	matchingScopes []string,
) error {

	db := s.connection(ctx)
	var rows []tenderListProjectionRow
	var prefix string
	var args []any
	source := `FROM procurement_list_unit u JOIN procurement p USING(source,external_id)`
	if len(matchingScopes) != 0 {
		prefix = `WITH affected AS (
			SELECT source,external_id,lot FROM procurement_match WHERE scope=ANY(?::STRING[])
		)`
		args = append(args, matchingScopes)
		// Point lookups keep unrelated procurement writes out of the scope switch's transaction.
		source = `FROM affected a
			INNER LOOKUP JOIN procurement_list_unit u ON (u.source,u.external_id,u.lot)=(a.source,a.external_id,a.lot)
			INNER LOOKUP JOIN procurement p ON (p.source,p.external_id)=(u.source,u.external_id)`
	}
	query := prefix + `
		SELECT u.source,u.external_id,u.lot,p.status AS procurement_status,
			(p.analysis_pending IS DISTINCT FROM false) AS analysis_pending,
			(q.source IS NOT NULL) AS qualification_present,
			(q.source IS NOT NULL AND q.pipeline_version=? AND q.admission IS NOT NULL
			 AND q.retry_at IS NULL AND coalesce(jsonb_array_length(q.admission),0)>0) AS qualification_current,
			coalesce(u.admission_state,'') AS admission_state,
			coalesce(u.evaluation_state,'') AS evaluation_state,u.nmc,u.payment_kind,u.payment_days,
			coalesce(u.match_input_version=q.input_version AND m.source IS NOT NULL
			 AND coalesce(root.done,false) AND coalesce(root.reason,'')='',false) AS match_current,
			to_jsonb(ARRAY(SELECT DISTINCT product.vendor_slug
				FROM unnest(u.vendor_product_ids) ids(product_id)
				JOIN catalog_products product ON product.product_id=ids.product_id
				WHERE product.vendor_slug<>'' ORDER BY product.vendor_slug)) AS list_vendors,
			u.contract_format,u.has_tech_spec,u.published_unix_nano,p.last_seen,u.lot_number
		` + source + `
		LEFT JOIN procurement_qualification q ON (q.source,q.external_id)=(u.source,u.external_id)
		LEFT JOIN procurement_match m ON
			(m.source,m.external_id,m.lot)=(u.source,u.external_id,u.lot) AND m.scope=?
		LEFT JOIN procurement_match_work root ON
			(root.source,root.external_id,root.lot,root.unit)=(m.source,m.external_id,m.lot,'')
		WHERE true`
	args = append(args, settings.QualificationVersion, settings.MatchingScope)
	if key != nil {
		query += ` AND (u.source,u.external_id)=(?,?)`
		args = append(args, key.Source, key.ExternalID)
	}
	if err := db.SelectContext(ctx, &rows, sqlx.Rebind(sqlx.DOLLAR, query), args...); err != nil {
		return fmt.Errorf("reading tender list projection facts: %w", err)
	}
	const batchSize = 250
	for start := 0; start < len(rows); start += batchSize {
		end := min(start+batchSize, len(rows))
		values := make([]string, 0, end-start)
		updateArgs := make([]any, 0, (end-start)*16)
		for _, row := range rows[start:end] {
			var listVendors []string
			if err := json.Unmarshal(row.VendorsJSON, &listVendors); err != nil {
				return fmt.Errorf("decoding tender list list_vendors: %w", err)
			}
			projection := projectTenderListUnit(tenderListProjectionInput{
				ProcurementStatus: row.ProcurementStatus, AnalysisPending: row.AnalysisPending,
				QualificationPresent: row.QualificationPresent, QualificationCurrent: row.QualificationCurrent,
				AdmissionState: row.AdmissionState, EvaluationState: row.EvaluationState, NMC: row.NMC,
				PaymentKind: row.PaymentKind, PaymentDays: row.PaymentDays, MatchCurrent: row.MatchCurrent,
				Vendors: normalizeTenderListVendors(listVendors), ContractFormat: row.ContractFormat,
				HasTechSpec: row.HasTechSpec,
			})
			published := row.LastSeen.UnixNano()
			if row.PublishedNano != nil {
				published = *row.PublishedNano
			}
			lotNumber := ""
			if row.LotNumber != nil {
				lotNumber = *row.LotNumber
			}
			values = append(values, `(?::STRING,?::STRING,?::STRING,?::BOOL,?::STRING,?::INT8,
				?::INT8,?::INT8,?::DECIMAL,?::INT8,?::INT8,?::STRING[],?::INT8,?::INT8,?::STRING,?::STRING)`)
			updateArgs = append(updateArgs, row.Source, row.ExternalID, row.Lot, projection.Visible,
				projection.PublicStatus, projection.StatusRank, projection.Score, projection.QueueScore,
				projection.QueueNMC, projection.PaymentRisk, projection.VendorRisk, projection.Vendors,
				projection.VendorSort, published, lotNumber, settings.Fingerprint)
		}
		updateQuery := `UPDATE procurement_list_unit AS u SET list_visible=v.list_visible,
			list_public_status=v.list_public_status,list_status_rank=v.list_status_rank,list_score=v.list_score,
			list_queue_score=v.list_queue_score,list_queue_nmc=v.list_queue_nmc,
			list_payment_risk=v.list_payment_risk,list_vendor_risk=v.list_vendor_risk,
			list_vendors=v.list_vendors,list_vendor_sort=v.list_vendor_sort,
			list_published_unix_nano=v.list_published_unix_nano,list_lot_number=v.list_lot_number,
			list_settings_fingerprint=v.list_settings_fingerprint FROM (VALUES ` +
			strings.Join(values, ",") + `) AS v(source,external_id,lot,list_visible,list_public_status,
			list_status_rank,list_score,list_queue_score,list_queue_nmc,list_payment_risk,list_vendor_risk,
			list_vendors,list_vendor_sort,list_published_unix_nano,list_lot_number,list_settings_fingerprint)
			WHERE (u.source,u.external_id,u.lot)=(v.source,v.external_id,v.lot)`
		if _, err := db.ExecContext(ctx, sqlx.Rebind(sqlx.DOLLAR, updateQuery), updateArgs...); err != nil {
			return fmt.Errorf("saving tender list projection batch: %w", err)
		}
	}
	return nil
}

const tenderListJSONNull = "null"

func tenderListUnits(
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) []tenderListUnit {

	if card.Deadline == nil {
		return nil
	}
	publicSource := listing.SourceValue(card.Key.Source)
	var publishedNano *int64
	if card.PublishedAt != nil {
		value := card.PublishedAt.UnixNano()
		publishedNano = &value
	}
	result := make([]tenderListUnit, 0, len(card.Lots))
	for _, lotID := range qualification.AdmissionLotIDs(card, qualification.SeparateLots(card)) {
		title := card.Title
		customer := tenderListCardCustomer(card)
		var lotNumber *string
		unitCard := card
		if lotID != "" {
			for i := range card.Lots {
				lot := &card.Lots[i]
				if lot.ID != lotID {
					continue
				}
				title = lot.Subject
				if len(lot.Customers) > 0 {
					customer = lot.Customers[0].Name
				}
				unitCard.Price, unitCard.InitialPrice = lot.Price, nil
				value := lot.Number
				if value == "" {
					value = lot.ID
				}
				lotNumber = &value
				break
			}
		}
		result = append(result, tenderListUnit{
			Lot:            lotID,
			PublicSource:   publicSource,
			Number:         card.Number,
			Title:          title,
			Customer:       customer,
			PublishedNano:  publishedNano,
			DeadlineNano:   card.Deadline.UnixNano(),
			NMC:            tenderListCardNMC(unitCard),
			LotNumber:      lotNumber,
			SearchText:     strings.ToLower(strings.Join([]string{title, customer, card.Number}, " ")),
			SourceSort:     listing.TextSortKey(listing.SourceLabel(publicSource)),
			TitleSort:      listing.TextSortKey(title),
			CustomerSort:   listing.TextSortKey(customer),
			ContractFormat: qualification.ContractFormat(card.Properties),
			HasTechSpec:    qualification.HasTechSpec(card, documents, lotID),
		})
	}
	return result
}

func (s *Storage) writeTenderListUnits(
	ctx context.Context,
	key entities.ProcurementKey,
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) error {

	units := tenderListUnits(card, documents)
	lots := make([]string, len(units))
	for i, unit := range units {
		lots[i] = unit.Lot
	}
	if _, err := s.connection(ctx).ExecContext(ctx, `
		DELETE FROM procurement_list_unit
		WHERE (source,external_id)=($1,$2) AND NOT (lot=ANY($3::STRING[]))
	`, key.Source, key.ExternalID, lots); err != nil {
		return fmt.Errorf("deleting obsolete tender list units: %w", err)
	}
	for _, unit := range units {
		_, err := s.connection(ctx).ExecContext(ctx, `
			INSERT INTO procurement_list_unit (
				source,external_id,lot,public_source,number,title,customer,published_unix_nano,deadline_unix_nano,nmc,
				lot_number,search_text,source_sort,title_sort,customer_sort,contract_format,has_tech_spec
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
			ON CONFLICT (source,external_id,lot) DO UPDATE SET
				public_source=excluded.public_source, number=excluded.number, title=excluded.title,
				customer=excluded.customer, published_unix_nano=excluded.published_unix_nano,
				deadline_unix_nano=excluded.deadline_unix_nano, nmc=excluded.nmc, lot_number=excluded.lot_number,
				search_text=excluded.search_text, source_sort=excluded.source_sort,
				title_sort=excluded.title_sort, customer_sort=excluded.customer_sort,
				contract_format=excluded.contract_format, has_tech_spec=excluded.has_tech_spec
		`, key.Source, key.ExternalID, unit.Lot, unit.PublicSource, unit.Number, unit.Title, unit.Customer,
			unit.PublishedNano, unit.DeadlineNano, unit.NMC, unit.LotNumber, unit.SearchText, unit.SourceSort,
			unit.TitleSort, unit.CustomerSort, unit.ContractFormat, unit.HasTechSpec)
		if err != nil {
			return fmt.Errorf("saving tender list unit %q: %w", unit.Lot, err)
		}
	}
	return s.rebuildTenderListAdmissionState(ctx, key)
}

func (s *Storage) rebuildTenderListAdmissionState(ctx context.Context, key entities.ProcurementKey) error {
	db := s.connection(ctx)
	var data []byte
	err := db.GetContext(ctx, &data, `
		SELECT coalesce(CASE WHEN retry_at IS NULL THEN admission END,'null'::JSONB)
		FROM procurement_qualification
		WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return fmt.Errorf("reading tender list admission state: %w", err)
	}
	// Keep the last completed decision during rechecks, including attempts awaiting a retry.
	if !missing && string(data) == tenderListJSONNull {
		return nil
	}
	var admissions []entities.QualificationAdmission
	if !missing {
		if err = json.Unmarshal(data, &admissions); err != nil {
			return fmt.Errorf("decoding tender list admission state: %w", err)
		}
	}
	lotIDs := make([]string, 0, len(admissions))
	for _, admission := range admissions {
		subject, nmc := tenderListAdmissionFacts(admission.Conditions)
		if _, err = db.ExecContext(ctx, `
			UPDATE procurement_list_unit SET
				admission_state=CASE WHEN $5='pending' THEN admission_state ELSE $4 END,
				evaluation_state=$5,
				list_software_verdict=CASE WHEN $5='pending' THEN list_software_verdict ELSE NULLIF($6,'') END,
				list_nmc_state=CASE WHEN $5='pending' THEN list_nmc_state ELSE NULLIF($7,'') END
			WHERE (source,external_id,lot)=($1,$2,$3)
		`, key.Source, key.ExternalID, admission.LotID, admission.State, admission.EvaluationState, subject, nmc); err != nil {
			return fmt.Errorf("saving tender list admission state: %w", err)
		}
		lotIDs = append(lotIDs, admission.LotID)
	}
	if _, err = db.ExecContext(ctx, `
		UPDATE procurement_list_unit SET admission_state=NULL,evaluation_state=NULL,
			list_software_verdict=NULL,list_nmc_state=NULL
		WHERE (source,external_id)=($1,$2) AND lot<>ALL($3::STRING[])
		  AND (admission_state IS NOT NULL OR evaluation_state IS NOT NULL
			OR list_software_verdict IS NOT NULL OR list_nmc_state IS NOT NULL)
	`, key.Source, key.ExternalID, lotIDs); err != nil {
		return fmt.Errorf("resetting tender list admission state: %w", err)
	}
	return nil
}

func tenderListAdmissionFacts(conditions []entities.QualificationCheck) (string, string) {
	var subject, nmc string
	for _, condition := range conditions {
		switch condition.Code {
		case entities.QualificationSoftware:
			subject = string(condition.Verdict)
		case entities.QualificationNMC:
			switch {
			case condition.Verdict == entities.QualificationYes:
				nmc = tenderListNMCKnown
			case condition.Verdict == entities.QualificationUnknown &&
				condition.ReasonCode == entities.QualificationPriceAbsent:
				nmc = "absent"
			}
		}
	}
	return subject, nmc
}

func (s *Storage) saveTenderListSummaryUnit(ctx context.Context, summary entities.ProcurementSummary) error {
	if err := s.writeTenderListSummaryUnit(ctx, summary); err != nil {
		return err
	}
	return s.refreshTenderListProjection(ctx, summary.Key)
}

func (s *Storage) writeTenderListSummaryUnit(ctx context.Context, summary entities.ProcurementSummary) error {
	card := entities.ProcurementCard{ProcurementSummary: summary}
	units := tenderListUnits(card, nil)
	if len(units) == 0 {
		_, err := s.connection(ctx).ExecContext(ctx, `
			DELETE FROM procurement_list_unit u USING procurement p
			WHERE (u.source,u.external_id)=(p.source,p.external_id)
			  AND (p.source,p.external_id)=($1,$2) AND coalesce(p.card_hash,'')=''
		`, summary.Key.Source, summary.Key.ExternalID)
		return err
	}
	unit := units[0]
	_, err := s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_list_unit (
			source,external_id,lot,public_source,number,title,customer,published_unix_nano,
			deadline_unix_nano,nmc,lot_number,search_text,source_sort,title_sort,customer_sort,
			contract_format,has_tech_spec
		)
		SELECT $1,$2,'',$3,$4,$5,$6,$7,$8,$9,NULL,$10,$11,$12,$13,$14,NULL
		FROM procurement p WHERE (p.source,p.external_id)=($1,$2) AND coalesce(p.card_hash,'')=''
		ON CONFLICT (source,external_id,lot) DO UPDATE SET
			public_source=excluded.public_source,number=excluded.number,title=excluded.title,
			customer=excluded.customer,published_unix_nano=excluded.published_unix_nano,
			deadline_unix_nano=excluded.deadline_unix_nano,nmc=excluded.nmc,
			search_text=excluded.search_text,source_sort=excluded.source_sort,title_sort=excluded.title_sort,
			customer_sort=excluded.customer_sort,contract_format=excluded.contract_format,
			has_tech_spec=NULL
	`, summary.Key.Source, summary.Key.ExternalID, unit.PublicSource, unit.Number, unit.Title, unit.Customer,
		unit.PublishedNano, unit.DeadlineNano, unit.NMC, unit.SearchText, unit.SourceSort, unit.TitleSort,
		unit.CustomerSort, unit.ContractFormat)
	if err != nil {
		return fmt.Errorf("saving tender list summary unit: %w", err)
	}
	return nil
}

func tenderListCardCustomer(card entities.ProcurementCard) string {
	if card.CustomerName != "" {
		return card.CustomerName
	}
	return card.Organizer.Name
}

func tenderListCardNMC(card entities.ProcurementCard) *float64 {
	price := card.Price
	if price == nil {
		price = card.InitialPrice
	}
	if price == nil || !tenderListRUB(card.Currency) {
		return nil
	}
	amount, err := strconv.ParseFloat(strings.ReplaceAll(strings.Join(strings.Fields(*price), ""), ",", "."), 64)
	if err != nil || amount <= 0 {
		return nil
	}
	return &amount
}

func tenderListRUB(currency string) bool {
	switch strings.ToLower(strings.TrimSpace(currency)) {
	case "rub", "rur", "₽", "руб", "руб.", "российский рубль":
		return true
	default:
		return false
	}
}
