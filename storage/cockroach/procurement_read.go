//nolint:goconst // Stored JSON state strings intentionally match persisted worker values.
package cockroach

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type tenderReadBaseRow struct {
	Source               string                     `db:"source"`
	ExternalID           string                     `db:"external_id"`
	Status               entities.ProcurementStatus `db:"status"`
	CardVersion          string                     `db:"card_version"`
	Card                 []byte                     `db:"card"`
	Summary              []byte                     `db:"qualification_summary"`
	InputVersion         string                     `db:"input_version"`
	QualificationVersion string                     `db:"qualification_version"`
	Admission            []byte                     `db:"admission"`
	AnalysisPending      *bool                      `db:"analysis_pending"`
	QualificationPending bool                       `db:"qualification_pending"`
	CardChanged          bool                       `db:"card_changed"`
	CardUnavailable      bool                       `db:"card_unavailable"`
	LastSeen             time.Time                  `db:"last_seen"`
}

type tenderReadDocumentRow struct {
	Source     string `db:"source"`
	ExternalID string `db:"external_id"`
	File       []byte `db:"file"`
	Object     []byte `db:"object"`
	State      string `db:"state"`
}

type tenderReadMatchRow struct {
	Source     string          `db:"source"`
	ExternalID string          `db:"external_id"`
	Lot        string          `db:"lot"`
	Version    string          `db:"version"`
	Scope      string          `db:"scope"`
	Unit       string          `db:"unit"`
	Done       bool            `db:"done"`
	Reason     string          `db:"reason"`
	Output     json.RawMessage `db:"output"`
}

type tenderVendorRow struct {
	Source     string `db:"source"`
	ExternalID string `db:"external_id"`
	Lot        string `db:"lot"`
	Version    string `db:"version"`
	Scope      string `db:"scope"`
	Vendor     string `db:"vendor_slug"`
}

type tenderReadMeta struct {
	row       tenderReadBaseRow
	documents []entities.QualificationDocument
}

type tenderListBaseRow struct {
	Source               string                     `db:"source"`
	ExternalID           string                     `db:"external_id"`
	Status               entities.ProcurementStatus `db:"status"`
	CardVersion          string                     `db:"card_version"`
	Number               string                     `db:"number"`
	URL                  string                     `db:"url"`
	Channel              string                     `db:"channel"`
	CardURL              string                     `db:"card_url"`
	Title                string                     `db:"title"`
	OriginalStatus       string                     `db:"original_status"`
	PublishedAt          *time.Time                 `db:"published_at"`
	InitialPrice         *string                    `db:"initial_price"`
	SmallBusinessesOnly  *bool                      `db:"small_businesses_only"`
	CustomerName         string                     `db:"customer_name"`
	Deadline             *time.Time                 `db:"deadline"`
	Kind                 string                     `db:"kind"`
	Organizer            []byte                     `db:"organizer"`
	Price                *string                    `db:"price"`
	Currency             string                     `db:"currency"`
	ContractFormat       string                     `db:"contract_format"`
	Partial              bool                       `db:"partial"`
	SeparateLots         bool                       `db:"separate_lots"`
	InputVersion         string                     `db:"input_version"`
	QualificationVersion string                     `db:"qualification_version"`
	Admission            []byte                     `db:"admission"`
	AnalysisPending      *bool                      `db:"analysis_pending"`
	QualificationPending bool                       `db:"qualification_pending"`
	CardChanged          bool                       `db:"card_changed"`
	CardUnavailable      bool                       `db:"card_unavailable"`
	LastSeen             time.Time                  `db:"last_seen"`
}

type tenderListDocumentFact struct {
	Source      string `db:"source"`
	ExternalID  string `db:"external_id"`
	LotID       string `db:"lot_id"`
	HasTechSpec bool   `db:"has_tech_spec"`
}

type tenderListLotRow struct {
	Source         string  `db:"source"`
	ExternalID     string  `db:"external_id"`
	ID             string  `db:"id"`
	Number         string  `db:"number"`
	Subject        string  `db:"subject"`
	Price          *string `db:"price"`
	OriginalStatus string  `db:"original_status"`
	Customers      []byte  `db:"customers"`
}

func (s *Storage) ReadTenderProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	now time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	return s.readTenderProcedures(ctx, settings, now, nil)
}

func (s *Storage) ReadTenderProcedure(
	ctx context.Context,
	key entities.ProcurementKey,
	settings entities.ProcurementFixtureSettings,
	now time.Time,
) (entities.ProcurementReadProcedure, bool, error) {

	procedures, err := s.readTenderProcedures(ctx, settings, now, &key)
	if err != nil {
		return entities.ProcurementReadProcedure{}, false, err
	}
	if len(procedures) == 0 {
		return entities.ProcurementReadProcedure{}, false, nil
	}
	return procedures[0], true, nil
}

// ReadTenderListProcedures projects only compact fields used by list summaries.
//
//nolint:gocognit,funlen // Three compact batches are assembled without loading detail payloads.
func (s *Storage) ReadTenderListProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	_ time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	rows, err := s.readTenderListBaseRows(ctx, settings.QualificationVersion)
	if err != nil {
		return nil, err
	}
	lots, err := s.readTenderListLots(ctx)
	if err != nil {
		return nil, err
	}
	documentFacts, err := s.readTenderListDocumentFacts(ctx)
	if err != nil {
		return nil, err
	}
	lotsByKey := make(map[entities.ProcurementKey][]tenderListLotRow)
	for _, lot := range lots {
		key := entities.ProcurementKey{Source: lot.Source, ExternalID: lot.ExternalID}
		lotsByKey[key] = append(lotsByKey[key], lot)
	}
	documentsByKey := make(map[entities.ProcurementKey]map[string]bool)
	for _, fact := range documentFacts {
		key := entities.ProcurementKey{Source: fact.Source, ExternalID: fact.ExternalID}
		if documentsByKey[key] == nil {
			documentsByKey[key] = make(map[string]bool)
		}
		documentsByKey[key][fact.LotID] = fact.HasTechSpec
	}
	procedures := make([]entities.ProcurementReadProcedure, 0, len(rows))
	byKey := make(map[entities.ProcurementKey]*entities.ProcurementReadProcedure, len(rows))
	for _, row := range rows {
		key := entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID}
		card, cardErr := tenderListCard(row, lotsByKey[key])
		if cardErr != nil {
			return nil, fmt.Errorf("projecting tender list card %s/%s: %w", row.Source, row.ExternalID, cardErr)
		}
		procedure := entities.ProcurementReadProcedure{
			Key: key, Card: card, CardVersion: row.CardVersion,
			QualificationVersion: row.QualificationVersion,
			QualificationPending: row.QualificationPending,
			CardChanged:          row.CardChanged, CardUnavailable: row.CardUnavailable, LastSeen: row.LastSeen,
			SeparateLots: row.SeparateLots,
			Vendors:      map[string][]string{}, Match: map[string]entities.ProcurementReadMatch{},
			Facts: map[string]entities.ProcurementReadFacts{},
		}
		if string(row.Admission) != "null" {
			if err = json.Unmarshal(row.Admission, &procedure.Admissions); err != nil {
				return nil, fmt.Errorf("decoding tender list admission %s/%s: %w", row.Source, row.ExternalID, err)
			}
		}
		if !procedure.QualificationPending {
			procedure.InputVersion = row.InputVersion
		}
		for _, admission := range admissionUnits(procedure.Admissions) {
			facts := entities.ProcurementReadFacts{
				PaymentKind: "unknown", ContractFormat: row.ContractFormat,
			}
			if documentsByKey[key][""] || documentsByKey[key][admission.LotID] {
				value := true
				facts.HasTechSpec = &value
			}
			procedure.Facts[admission.LotID] = facts
		}
		procedures = append(procedures, procedure)
		byKey[key] = &procedures[len(procedures)-1]
	}
	if len(procedures) == 0 {
		return procedures, nil
	}
	generation := ""
	if settings.Index != "" && settings.MatchingPipeline != "" {
		generation, err = s.IndexGeneration(ctx, settings.Index)
		if err != nil {
			return nil, fmt.Errorf("reading tender list matching generation: %w", err)
		}
	}
	if err = s.projectTenderListMatches(ctx, byKey, settings, generation); err != nil {
		return nil, err
	}
	if err = s.projectTenderVendors(ctx, byKey, settings, generation, "", ""); err != nil {
		return nil, err
	}
	return procedures, nil
}

//nolint:gocognit,funlen // Batch projection keeps one snapshot and no row-wise reads.
func (s *Storage) readTenderProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	_ time.Time,
	key *entities.ProcurementKey,
) ([]entities.ProcurementReadProcedure, error) {

	source, externalID := "", ""
	if key != nil {
		source, externalID = key.Source, key.ExternalID
	}
	rows, err := s.readTenderBaseRows(ctx, settings.QualificationVersion, source, externalID)
	if err != nil {
		return nil, err
	}
	procedures := make([]entities.ProcurementReadProcedure, 0, len(rows))
	byKey := make(map[entities.ProcurementKey]*entities.ProcurementReadProcedure, len(rows))
	meta := make(map[entities.ProcurementKey]*tenderReadMeta, len(rows))
	for _, row := range rows {
		procedure := entities.ProcurementReadProcedure{
			Key:                  entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
			CardVersion:          row.CardVersion,
			QualificationVersion: row.QualificationVersion,
			CardChanged:          row.CardChanged,
			CardUnavailable:      row.CardUnavailable,
			LastSeen:             row.LastSeen,
			Vendors:              map[string][]string{},
			Match:                map[string]entities.ProcurementReadMatch{},
			Facts:                map[string]entities.ProcurementReadFacts{},
		}
		if err = json.Unmarshal(row.Card, &procedure.Card); err != nil {
			return nil, fmt.Errorf("decoding tender card %s/%s: %w", row.Source, row.ExternalID, err)
		}
		procedure.Card.Key = procedure.Key
		procedure.Card.Status = row.Status
		procedure.SeparateLots = qualification.SeparateLots(procedure.Card)
		if string(row.Admission) != "null" {
			if err = json.Unmarshal(row.Admission, &procedure.Admissions); err != nil {
				return nil, fmt.Errorf("decoding tender admission %s/%s: %w", row.Source, row.ExternalID, err)
			}
		}
		procedures = append(procedures, procedure)
		stored := &procedures[len(procedures)-1]
		byKey[stored.Key] = stored
		meta[stored.Key] = &tenderReadMeta{row: row}
	}
	if len(procedures) == 0 {
		return procedures, nil
	}
	documents, err := s.readTenderDocuments(ctx, source, externalID)
	if err != nil {
		return nil, err
	}
	for procedureKey, procedure := range byKey {
		procedureMeta := meta[procedureKey]
		procedureMeta.documents = qualificationDocumentsForRead(
			procedure.Card,
			procedure.CardVersion,
			documents[procedureKey],
		)
		qualificationVersion := settings.QualificationVersion
		if qualificationVersion == "" {
			qualificationVersion = procedure.QualificationVersion
		}
		currentVersions, versionErr := tenderQualificationVersions(
			*procedure,
			procedureMeta.documents,
			procedureMeta.row.Summary,
			qualificationVersion,
		)
		if versionErr != nil {
			return nil, fmt.Errorf(
				"projecting qualification version %s/%s: %w",
				procedureKey.Source,
				procedureKey.ExternalID,
				versionErr,
			)
		}
		current := containsReadVersion(currentVersions, procedureMeta.row.InputVersion)
		procedure.QualificationPending = procedureMeta.row.QualificationPending || !current
		if current {
			procedure.InputVersion = procedureMeta.row.InputVersion
		}
		for _, admission := range admissionUnits(procedure.Admissions) {
			facts := procedure.Facts[admission.LotID]
			facts.HasTechSpec = qualification.HasTechSpec(procedure.Card, procedureMeta.documents, admission.LotID)
			procedure.Facts[admission.LotID] = facts
		}
	}
	generation := ""
	if settings.Index != "" && settings.MatchingPipeline != "" {
		generation, err = s.IndexGeneration(ctx, settings.Index)
		if err != nil {
			return nil, fmt.Errorf("reading tender matching generation: %w", err)
		}
	}
	if err = s.projectTenderMatches(ctx, byKey, settings, generation, source, externalID); err != nil {
		return nil, err
	}
	if err = s.projectTenderVendors(ctx, byKey, settings, generation, source, externalID); err != nil {
		return nil, err
	}
	return procedures, nil
}

func (s *Storage) readTenderBaseRows(
	ctx context.Context,
	qualificationVersion string,
	source string,
	externalID string,
) ([]tenderReadBaseRow, error) {

	var rows []tenderReadBaseRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT p.source, p.external_id, p.status,
			coalesce(v.hash, '') AS card_version,
			coalesce(v.card, p.summary) AS card,
			coalesce(p.qualification_summary->'fingerprint', p.summary) AS qualification_summary,
			coalesce(q.input_version, '') AS input_version,
			coalesce(q.pipeline_version, '') AS qualification_version,
			coalesce(q.admission, 'null'::JSONB) AS admission, p.analysis_pending,
			(p.analysis_pending IS DISTINCT FROM false OR q.source IS NULL OR ($1 <> '' AND q.pipeline_version <> $1)
				OR q.admission IS NULL OR q.retry_at IS NOT NULL)
				AS qualification_pending,
			CASE WHEN p.qualification_summary IS NOT NULL THEN
				((p.qualification_summary->'observed') - 'updatedAt') IS DISTINCT FROM (p.summary - 'updatedAt')
			ELSE (w.retry_at IS NOT NULL OR w.last_error IS NOT NULL) AND (
				p.next_refresh IS NOT NULL OR coalesce(p.summary->>'status' <> p.status, false)
				OR coalesce(p.summary->>'title' <> v.card->>'title', false)
				OR coalesce(p.summary->>'deadline' <> v.card->>'deadline', false)
				OR coalesce(p.summary->>'initialPrice' <> v.card->>'initialPrice', false)
				OR coalesce(p.summary->>'smallBusinessesOnly' <> v.card->>'smallBusinessesOnly', false)
			) END AS card_changed,
			(w.source IS NOT NULL AND w.retry_at IS NULL AND w.last_error IS NOT NULL
				AND (p.card_hash IS NULL OR p.card_hash = '')) AS card_unavailable,
			p.last_seen
		FROM procurement p
		LEFT JOIN procurement_card_version v
		  ON (v.source, v.external_id, v.hash) = (p.source, p.external_id, p.card_hash)
		LEFT JOIN procurement_qualification q
		  ON (q.source, q.external_id) = (p.source, p.external_id)
		LEFT JOIN procurement_work w
		  ON (w.source, w.external_id, w.stage, w.file_key) = (p.source, p.external_id, 'card', '')
		WHERE p.status IN ('open', 'unknown')
		  AND ($2 = '' OR (p.source, p.external_id) = ($2, $3))
		ORDER BY p.source, p.external_id
	`, qualificationVersion, source, externalID)
	if err != nil {
		return nil, fmt.Errorf("projecting tender procedures: %w", err)
	}
	return rows, nil
}

func (s *Storage) readTenderListBaseRows(
	ctx context.Context,
	qualificationVersion string,
) ([]tenderListBaseRow, error) {

	var rows []tenderListBaseRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT p.source, p.external_id, p.status, p.last_seen,
			coalesce(v.hash, '') AS card_version,
			coalesce(coalesce(v.card, p.summary)->>'number', '') AS number,
			coalesce(coalesce(v.card, p.summary)->>'url', '') AS url,
			coalesce(coalesce(v.card, p.summary)->>'channel', '') AS channel,
			coalesce(coalesce(v.card, p.summary)->>'cardUrl', '') AS card_url,
			coalesce(coalesce(v.card, p.summary)->>'title', '') AS title,
			coalesce(coalesce(v.card, p.summary)->>'originalStatus', '') AS original_status,
			nullif(coalesce(v.card, p.summary)->>'publishedAt', '')::TIMESTAMPTZ AS published_at,
			coalesce(v.card, p.summary)->>'initialPrice' AS initial_price,
			(coalesce(v.card, p.summary)->>'smallBusinessesOnly')::BOOL AS small_businesses_only,
			coalesce(coalesce(v.card, p.summary)->>'customerName', '') AS customer_name,
			nullif(coalesce(v.card, p.summary)->>'deadline', '')::TIMESTAMPTZ AS deadline,
			coalesce(coalesce(v.card, p.summary)->>'kind', '') AS kind,
			coalesce(coalesce(v.card, p.summary)->'organizer', '{}'::JSONB) AS organizer,
			coalesce(v.card, p.summary)->>'price' AS price,
			coalesce(coalesce(v.card, p.summary)->>'currency', '') AS currency,
			CASE
				WHEN EXISTS (
					SELECT 1 FROM jsonb_each_text(
						coalesce(coalesce(v.card, p.summary)->'properties', '{}'::JSONB)
					) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%договор%'
					  AND (lower(property.key || ' ' || property.value) LIKE '%заказчик%'
					       OR lower(property.key || ' ' || property.value) LIKE '%покупател%')
				) THEN 'customer_template'
				WHEN EXISTS (
					SELECT 1 FROM jsonb_each_text(
						coalesce(coalesce(v.card, p.summary)->'properties', '{}'::JSONB)
					) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%договор%'
					  AND (lower(property.key || ' ' || property.value) LIKE '%поставщик%'
					       OR lower(property.key || ' ' || property.value) LIKE '%наш шаблон%')
				) THEN 'supplier_template'
				WHEN EXISTS (
					SELECT 1 FROM jsonb_each_text(
						coalesce(coalesce(v.card, p.summary)->'properties', '{}'::JSONB)
					) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%по счет%'
					   OR (lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%счет%'
					       AND lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%без договор%')
				) THEN 'by_invoice'
				ELSE 'unknown'
			END AS contract_format,
			coalesce((coalesce(v.card, p.summary)->>'partial')::BOOL, false) AS partial,
			coalesce((
				SELECT lower(replace(replace(property.value, 'ё', 'е'), 'Ё', 'Е')) IN (
					'разрешена подача по отдельным лотам', 'допускается подача по отдельным лотам',
					'по отдельным лотам'
				)
				FROM jsonb_each_text(coalesce(coalesce(v.card, p.summary)->'properties', '{}'::JSONB)) AS property
				WHERE lower(replace(replace(property.key, 'ё', 'е'), 'Ё', 'Е')) IN (
					'порядок подачи предложений', 'подача по лотам', 'порядок подачи'
				)
				ORDER BY CASE lower(replace(replace(property.key, 'ё', 'е'), 'Ё', 'Е'))
					WHEN 'порядок подачи предложений' THEN 1 WHEN 'подача по лотам' THEN 2 ELSE 3 END,
					property.key
				LIMIT 1
			), false) AS separate_lots,
			coalesce(q.input_version, '') AS input_version,
			coalesce(q.pipeline_version, '') AS qualification_version,
			coalesce(q.admission, 'null'::JSONB) AS admission, p.analysis_pending,
			(p.analysis_pending IS DISTINCT FROM false OR q.source IS NULL OR ($1 <> '' AND q.pipeline_version <> $1)
				OR q.admission IS NULL OR q.retry_at IS NOT NULL) AS qualification_pending,
			CASE WHEN p.qualification_summary IS NOT NULL THEN
				((p.qualification_summary->'observed') - 'updatedAt') IS DISTINCT FROM (p.summary - 'updatedAt')
			ELSE (card_work.retry_at IS NOT NULL OR card_work.last_error IS NOT NULL) AND (
				p.next_refresh IS NOT NULL OR coalesce(p.summary->>'status' <> p.status, false)
				OR coalesce(p.summary->>'title' <> v.card->>'title', false)
				OR coalesce(p.summary->>'deadline' <> v.card->>'deadline', false)
				OR coalesce(p.summary->>'initialPrice' <> v.card->>'initialPrice', false)
				OR coalesce(p.summary->>'smallBusinessesOnly' <> v.card->>'smallBusinessesOnly', false)
			) END AS card_changed,
			(card_work.source IS NOT NULL AND card_work.retry_at IS NULL AND card_work.last_error IS NOT NULL
				AND (p.card_hash IS NULL OR p.card_hash = '')) AS card_unavailable
		FROM procurement p
		LEFT JOIN procurement_card_version v
		  ON (v.source, v.external_id, v.hash) = (p.source, p.external_id, p.card_hash)
		LEFT JOIN procurement_qualification q
		  ON (q.source, q.external_id) = (p.source, p.external_id)
		LEFT JOIN procurement_work card_work
		  ON (card_work.source,card_work.external_id,card_work.stage,card_work.file_key) =
		     (p.source,p.external_id,'card','')
		WHERE p.status IN ('open', 'unknown')
		ORDER BY p.source, p.external_id
	`, qualificationVersion)
	if err != nil {
		return nil, fmt.Errorf("projecting tender list procedures: %w", err)
	}
	return rows, nil
}

func (s *Storage) readTenderListLots(ctx context.Context) ([]tenderListLotRow, error) {
	var rows []tenderListLotRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT p.source, p.external_id,
			coalesce(lot->>'id', '') AS id, coalesce(lot->>'number', '') AS number,
			coalesce(lot->>'subject', '') AS subject, lot->>'price' AS price,
			coalesce(lot->>'originalStatus', '') AS original_status,
			coalesce(lot->'customers', '[]'::JSONB) AS customers
		FROM procurement p
		LEFT JOIN procurement_card_version v
		  ON (v.source, v.external_id, v.hash) = (p.source, p.external_id, p.card_hash)
		CROSS JOIN LATERAL jsonb_array_elements(
			coalesce(coalesce(v.card, p.summary)->'lots', '[]'::JSONB)
		) WITH ORDINALITY AS expanded(lot, ordinal)
		WHERE p.status IN ('open', 'unknown')
		ORDER BY p.source, p.external_id, ordinal
	`)
	if err != nil {
		return nil, fmt.Errorf("projecting tender list lots: %w", err)
	}
	return rows, nil
}

func (s *Storage) readTenderListDocumentFacts(ctx context.Context) ([]tenderListDocumentFact, error) {
	var rows []tenderListDocumentFact
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH expected AS (
			SELECT p.source, p.external_id, coalesce(actual.file, expected.file) AS file
			FROM procurement p
			JOIN procurement_card_version v
			  ON (v.source,v.external_id,v.hash) = (p.source,p.external_id,p.card_hash)
			CROSS JOIN LATERAL jsonb_array_elements(coalesce(v.card->'files', '[]'::JSONB)) AS expected(file)
			LEFT JOIN LATERAL (
				SELECT stored.file FROM procurement_file stored
				WHERE (stored.source,stored.external_id) = (p.source,p.external_id) AND stored.active
				  AND coalesce(stored.file->>'lotId', '') = coalesce(expected.file->>'lotId', '')
				  AND (
					(coalesce(expected.file->>'id', '') <> '' AND stored.file->>'id' = expected.file->>'id')
					OR (coalesce(expected.file->>'id', '') = '' AND coalesce(stored.file->>'id', '') = ''
						AND split_part(split_part(coalesce(stored.file->>'url', ''), '?', 1), '#', 1) =
							split_part(split_part(coalesce(expected.file->>'url', ''), '?', 1), '#', 1))
				  )
				ORDER BY stored.file_key LIMIT 1
			) AS actual ON true
			WHERE p.status IN ('open', 'unknown')
		), partial_active AS (
			SELECT p.source, p.external_id, f.file
			FROM procurement p
			JOIN procurement_card_version v
			  ON (v.source,v.external_id,v.hash) = (p.source,p.external_id,p.card_hash)
			JOIN procurement_file f ON (f.source,f.external_id) = (p.source,p.external_id)
			WHERE p.status IN ('open', 'unknown') AND f.active
			  AND coalesce((v.card->>'partial')::BOOL, false)
		), considered AS (
			SELECT * FROM expected UNION ALL SELECT * FROM partial_active
		)
		SELECT source, external_id, coalesce(file->>'lotId', '') AS lot_id,
			bool_or(
				lower(replace(replace(coalesce(file->>'name', ''), 'ё', 'е'), 'Ё', 'Е')) LIKE '%техническ%'
				OR lower(replace(replace(coalesce(file->>'name', ''), 'ё', 'е'), 'Ё', 'Е')) LIKE '%техзадан%'
				OR lower(replace(replace(coalesce(file->>'name', ''), 'ё', 'е'), 'Ё', 'Е')) ~
				   '(^|[^[:alnum:]])тз([^[:alnum:]]|$)'
			) AS has_tech_spec
		FROM considered
		GROUP BY source, external_id, coalesce(file->>'lotId', '')
		ORDER BY source, external_id, lot_id
	`)
	if err != nil {
		return nil, fmt.Errorf("projecting tender list document facts: %w", err)
	}
	return rows, nil
}

func tenderListCard(
	row tenderListBaseRow,
	lots []tenderListLotRow,
) (entities.ProcurementCard, error) {

	key := entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID}
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: row.Number, URL: row.URL, Channel: row.Channel, CardURL: row.CardURL,
			Title: row.Title, Status: row.Status, OriginalStatus: row.OriginalStatus,
			PublishedAt: row.PublishedAt, InitialPrice: row.InitialPrice,
			SmallBusinessesOnly: row.SmallBusinessesOnly, CustomerName: row.CustomerName, Deadline: row.Deadline,
		},
		Kind: row.Kind, Price: row.Price, Currency: row.Currency, Partial: row.Partial,
		Lots: make([]entities.ProcurementLot, 0, len(lots)),
	}
	if err := json.Unmarshal(row.Organizer, &card.Organizer); err != nil {
		return entities.ProcurementCard{}, fmt.Errorf("decoding tender list organizer: %w", err)
	}
	for _, rowLot := range lots {
		lot := entities.ProcurementLot{
			ID: rowLot.ID, Number: rowLot.Number, Subject: rowLot.Subject,
			Price: rowLot.Price, OriginalStatus: rowLot.OriginalStatus,
		}
		if err := json.Unmarshal(rowLot.Customers, &lot.Customers); err != nil {
			return entities.ProcurementCard{}, fmt.Errorf("decoding tender list lot customers: %w", err)
		}
		card.Lots = append(card.Lots, lot)
	}
	return card, nil
}

func (s *Storage) readTenderDocuments(
	ctx context.Context,
	source string,
	externalID string,
) (map[entities.ProcurementKey][]tenderReadDocumentRow, error) {

	var rows []tenderReadDocumentRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT f.source, f.external_id, f.file, coalesce(v.object, '{}'::JSONB) AS object,
			CASE
				WHEN v.hash IS NOT NULL THEN 'ready'
				WHEN w.file_key IS NOT NULL AND w.retry_at IS NULL THEN 'unavailable'
				WHEN w.retry_at IS NOT NULL THEN 'pending'
				ELSE 'missing'
			END AS state
		FROM procurement_file f
		LEFT JOIN procurement_file_version v
		  ON (v.source,v.external_id,v.file_key,v.hash) = (f.source,f.external_id,f.file_key,f.content_hash)
		LEFT JOIN procurement_work w
		  ON (w.source,w.external_id,w.stage,w.file_key) = (f.source,f.external_id,'attachment',f.file_key)
		WHERE f.active AND ($1 = '' OR (f.source, f.external_id) = ($1, $2))
		ORDER BY f.source, f.external_id, f.file_key
	`, source, externalID)
	if err != nil {
		return nil, fmt.Errorf("projecting tender documents: %w", err)
	}
	grouped := make(map[entities.ProcurementKey][]tenderReadDocumentRow)
	for _, row := range rows {
		key := entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID}
		grouped[key] = append(grouped[key], row)
	}
	return grouped, nil
}

func qualificationDocumentsForRead(
	card entities.ProcurementCard,
	cardVersion string,
	rows []tenderReadDocumentRow,
) []entities.QualificationDocument {

	if cardVersion == "" {
		return nil
	}
	byID := make(map[string]entities.QualificationDocument, len(rows))
	fileIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		document := entities.QualificationDocument{State: row.State}
		if json.Unmarshal(row.File, &document.File) != nil {
			continue
		}
		if row.State == "ready" {
			document.Object = new(entities.ProcurementObject)
			if json.Unmarshal(row.Object, document.Object) != nil {
				document.Object = nil
				document.State = "unavailable"
			}
		}
		id := procurementFileID(document.File)
		fileIDs = append(fileIDs, id)
		byID[id] = document
	}
	documents := make([]entities.QualificationDocument, 0, len(card.Files)+1)
	for _, file := range card.Files {
		id := procurementFileID(file)
		document, present := byID[id]
		if !present {
			document = entities.QualificationDocument{File: file, State: "missing"}
		}
		delete(byID, id)
		documents = append(documents, document)
	}
	if card.Partial {
		for _, id := range fileIDs {
			if document, present := byID[id]; present {
				documents = append(documents, document)
			}
		}
		return documents
	}
	if len(byID) > 0 {
		documents = append(documents, entities.QualificationDocument{State: "unexpected"})
	}
	return documents
}

func tenderQualificationVersions(
	procedure entities.ProcurementReadProcedure,
	documents []entities.QualificationDocument,
	summary json.RawMessage,
	pipeline string,
) ([]string, error) {

	input := entities.QualificationInput{
		Key: procedure.Key, Card: procedure.Card, CardVersion: procedure.CardVersion,
		CardChanged: procedure.CardChanged, CardUnavailable: procedure.CardUnavailable,
		Documents: documents, PipelineVersion: pipeline,
	}
	stable := input
	stable.Card.Files = append([]entities.ProcurementFile(nil), input.Card.Files...)
	for i := range stable.Card.Files {
		stable.Card.Files[i].URL = unsignedURL(stable.Card.Files[i].URL)
	}
	stable.Documents = append([]entities.QualificationDocument(nil), input.Documents...)
	for i := range stable.Documents {
		stable.Documents[i].File.URL = unsignedURL(stable.Documents[i].File.URL)
	}
	versions := make([]string, 0, 2)
	for _, expired := range []bool{false, true} {
		payload, err := json.Marshal(struct {
			Input   entities.QualificationInput `json:"input"`
			Summary json.RawMessage             `json:"summary"`
			Expired bool                        `json:"expired"`
		}{Input: stable, Summary: summary, Expired: expired})
		if err != nil {
			return nil, err
		}
		versions = append(versions, fingerprint(payload))
	}
	return versions, nil
}

func (s *Storage) projectTenderMatches(
	ctx context.Context,
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	source string,
	externalID string,
) error {

	var rows []tenderReadMatchRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT m.source, m.external_id, m.lot, m.version, m.scope,
			w.unit, w.done, w.reason,
			coalesce(CASE WHEN w.unit = '' THEN w.output ELSE
				jsonb_build_object('state', w.output->'state', 'quote', w.output->'quote') END, '{}'::JSONB) AS output
		FROM procurement_match m
		JOIN procurement_match_work w USING (source, external_id, lot)
		WHERE ($1 = '' OR (m.source, m.external_id) = ($1, $2))
		ORDER BY m.source, m.external_id, m.lot, w.unit
	`, source, externalID)
	if err != nil {
		return fmt.Errorf("projecting tender matching state: %w", err)
	}
	return projectTenderMatchRows(procedures, settings, generation, rows)
}

func projectTenderMatchRows(
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	rows []tenderReadMatchRow,
) error {

	type groupKey struct {
		entities.ProcurementKey

		Lot string
	}
	groups := make(map[groupKey][]tenderReadMatchRow)
	for _, row := range rows {
		key := groupKey{
			ProcurementKey: entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
			Lot:            row.Lot,
		}
		groups[key] = append(groups[key], row)
	}
	strict := generation != "" && settings.MatchingPipeline != "" && settings.QualificationVersion != ""
	wantScope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, generation)
	for key, group := range groups {
		procedure := procedures[key.ProcurementKey]
		if procedure == nil || procedure.InputVersion == "" || strict && group[0].Scope != wantScope {
			continue
		}
		wantVersion := matching.Digest(
			procedure.InputVersion,
			settings.QualificationVersion,
			generation,
			settings.MatchingPipeline,
		)
		if strict && group[0].Version != wantVersion {
			continue
		}
		projection, facts, projectionErr := tenderMatchProjection(group)
		if projectionErr != nil {
			return fmt.Errorf(
				"projecting tender match %s/%s/%s: %w",
				key.Source,
				key.ExternalID,
				key.Lot,
				projectionErr,
			)
		}
		previous := procedure.Facts[key.Lot]
		facts.HasTechSpec = previous.HasTechSpec
		if facts.ContractFormat == "" || facts.ContractFormat == "unknown" {
			facts.ContractFormat = previous.ContractFormat
		}
		projection.Version, projection.Scope = group[0].Version, group[0].Scope
		procedure.Match[key.Lot] = projection
		procedure.Facts[key.Lot] = facts
	}
	return nil
}

func (s *Storage) projectTenderListMatches(
	ctx context.Context,
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
) error {

	var rows []tenderReadMatchRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT m.source, m.external_id, m.lot, m.version, m.scope,
			w.unit, w.done, w.reason,
			coalesce(CASE WHEN w.unit = '' THEN
				jsonb_build_object('lot_facts', coalesce(w.output->'lot_facts', '[]'::JSONB))
			ELSE jsonb_build_object(
				'state', w.output->'state',
				'quote', CASE WHEN w.output->'quote' IS NULL THEN NULL ELSE jsonb_build_object(
					'totalRub', w.output->'quote'->'totalRub',
					'components', coalesce((
						SELECT jsonb_agg(jsonb_build_object(
							'unitPriceRub', component->'unitPriceRub', 'hasVat', component->'hasVat'
						))
						FROM jsonb_array_elements(
							coalesce(w.output->'quote'->'components', '[]'::JSONB)
						) AS component
					), '[]'::JSONB)
				) END
			) END, '{}'::JSONB) AS output
		FROM procurement_match m
		JOIN procurement p USING (source, external_id)
		JOIN procurement_match_work w USING (source, external_id, lot)
		WHERE p.status IN ('open', 'unknown')
		ORDER BY m.source, m.external_id, m.lot, w.unit
	`)
	if err != nil {
		return fmt.Errorf("projecting compact tender matching state: %w", err)
	}
	return projectTenderMatchRows(procedures, settings, generation, rows)
}

//nolint:gocognit // This is the compact counterpart of matching assembly over persisted row states.
func tenderMatchProjection(
	rows []tenderReadMatchRow,
) (entities.ProcurementReadMatch, entities.ProcurementReadFacts, error) {

	projection := entities.ProcurementReadMatch{Present: len(rows) > 0}
	facts := entities.ProcurementReadFacts{PaymentKind: "unknown", ContractFormat: "unknown"}
	if len(rows) == 0 || rows[0].Unit != "" || !rows[0].Done || rows[0].Reason != "" {
		return projection, facts, nil
	}
	var requirements matching.RequirementSet
	if err := json.Unmarshal(rows[0].Output, &requirements); err != nil {
		return projection, facts, err
	}
	facts = matching.CommercialFacts(requirements.LotFacts)
	partial := tenderPartialAllowed(requirements)
	ready, lines := true, 0
	vatUnconfirmed := false
	total := new(big.Rat)
	for _, row := range rows[1:] {
		if !row.Done || row.Reason != "" {
			ready = false
			continue
		}
		var result matching.LineMatch
		if err := json.Unmarshal(row.Output, &result); err != nil {
			return projection, facts, err
		}
		if !partial && result.State != "matched" {
			ready = false
		}
		if result.State != "matched" {
			continue
		}
		if result.Quote == nil {
			return projection, facts, fmt.Errorf("matched row %s has no quote", row.Unit)
		}
		for _, component := range result.Quote.Components {
			if component.Price == nil {
				return projection, facts, fmt.Errorf("matched row %s has an unpriced component", row.Unit)
			}
			lines++
		}
		if matching.QuoteVATUnconfirmed(result.Quote) {
			vatUnconfirmed = true
		}
		value, ok := new(big.Rat).SetString(result.Quote.Total)
		if !ok {
			return projection, facts, fmt.Errorf("matched row %s has invalid total", row.Unit)
		}
		total.Add(total, value)
	}
	if ready && lines > 0 {
		projection.Ready = true
		projection.DraftTotal = total.FloatString(2)
		projection.CatalogVATUnconfirmed = vatUnconfirmed
	}
	return projection, facts, nil
}

func tenderPartialAllowed(requirements matching.RequirementSet) bool {
	allowed := false
	for _, fact := range requirements.LotFacts {
		if fact.Field != "partial_bid" {
			continue
		}
		if fact.Qualifier != "allowed" || fact.Action == "conflict" || len(fact.Evidence) == 0 {
			return false
		}
		allowed = true
	}
	return allowed
}

func (s *Storage) projectTenderVendors(
	ctx context.Context,
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	source string,
	externalID string,
) error {

	vendors, err := s.readTenderVendors(ctx, source, externalID)
	if err != nil {
		return err
	}
	strict := generation != "" && settings.MatchingPipeline != "" && settings.QualificationVersion != ""
	wantScope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, generation)
	for _, vendor := range vendors {
		procedure := procedures[entities.ProcurementKey{Source: vendor.Source, ExternalID: vendor.ExternalID}]
		if procedure == nil || procedure.InputVersion == "" || strict && vendor.Scope != wantScope {
			continue
		}
		wantVersion := matching.Digest(
			procedure.InputVersion,
			settings.QualificationVersion,
			generation,
			settings.MatchingPipeline,
		)
		if strict && vendor.Version != wantVersion || containsVendor(procedure.Vendors[vendor.Lot], vendor.Vendor) {
			continue
		}
		procedure.Vendors[vendor.Lot] = append(procedure.Vendors[vendor.Lot], vendor.Vendor)
	}
	return nil
}

func (s *Storage) readTenderVendors(
	ctx context.Context,
	source string,
	externalID string,
) ([]tenderVendorRow, error) {

	var vendors []tenderVendorRow
	err := s.connection(ctx).SelectContext(ctx, &vendors, `
		SELECT DISTINCT m.source, m.external_id, m.lot, m.version, m.scope, p.vendor_slug
		FROM procurement_match m
		JOIN procurement proc USING (source, external_id)
		JOIN procurement_match_work w USING (source, external_id, lot)
		CROSS JOIN LATERAL jsonb_array_elements(
			coalesce(w.output->'quote'->'components', '[]'::JSONB)
		) AS component
		JOIN catalog_products p ON p.product_id = (component->>'productId')::INT8
		WHERE proc.status IN ('open', 'unknown') AND w.done AND w.reason = '' AND p.vendor_slug <> ''
		  AND ($1 = '' OR (m.source, m.external_id) = ($1, $2))
		ORDER BY m.source, m.external_id, m.lot, p.vendor_slug
	`, source, externalID)
	if err != nil {
		return nil, fmt.Errorf("projecting tender vendors: %w", err)
	}
	return vendors, nil
}

func admissionUnits(admissions []entities.QualificationAdmission) []entities.QualificationAdmission {
	if len(admissions) == 0 {
		return []entities.QualificationAdmission{{}}
	}
	return admissions
}

func containsReadVersion(versions []string, value string) bool {
	for _, version := range versions {
		if version == value && value != "" {
			return true
		}
	}
	return false
}

func (s *Storage) ReadTenderSourceStates(ctx context.Context) ([]entities.ProcurementSourceReadState, error) {
	var rows []struct {
		Source    string    `db:"source"`
		UpdatedAt time.Time `db:"updated_at"`
		Error     string    `db:"error"`
	}
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH freshness AS (
			SELECT source, max(last_seen) AS updated_at FROM procurement GROUP BY source
		), failures AS (
			SELECT source, max(last_error) AS error
			FROM procurement_work WHERE last_error IS NOT NULL GROUP BY source
		)
		SELECT s.source,
			coalesce(s.completed_through, f.updated_at, '1970-01-01T00:00:00Z'::TIMESTAMPTZ) AS updated_at,
			coalesce(e.error, '') AS error
		FROM procurement_source_state s
		LEFT JOIN freshness f ON f.source = s.source
		LEFT JOIN failures e ON e.source = s.source
		ORDER BY s.source
	`)
	if err != nil {
		return nil, fmt.Errorf("reading tender source states: %w", err)
	}
	states := make([]entities.ProcurementSourceReadState, 0, len(rows))
	for _, row := range rows {
		states = append(states, entities.ProcurementSourceReadState{
			Source: row.Source, UpdatedAt: row.UpdatedAt, Error: row.Error,
		})
	}
	return states, nil
}

func containsVendor(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
