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
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/roseltorg"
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
	Card                 []byte                     `db:"card"`
	ContractFormat       string                     `db:"contract_format"`
	SeparateLots         bool                       `db:"separate_lots"`
	SnapshotReady        bool                       `db:"snapshot_ready"`
	InputVersion         string                     `db:"input_version"`
	QualificationVersion string                     `db:"qualification_version"`
	Admission            []byte                     `db:"admission"`
	AnalysisPending      *bool                      `db:"analysis_pending"`
	QualificationPending bool                       `db:"qualification_pending"`
	CardChanged          bool                       `db:"card_changed"`
	CardUnavailable      bool                       `db:"card_unavailable"`
	TechSpecLots         []byte                     `db:"tech_spec_lots"`
	TechSpecReady        bool                       `db:"tech_spec_ready"`
	ListHidden           bool                       `db:"list_hidden"`
	LastSeen             time.Time                  `db:"last_seen"`
}

type tenderListDocumentFact struct {
	Source      string `db:"source"`
	ExternalID  string `db:"external_id"`
	LotID       string `db:"lot_id"`
	HasTechSpec bool   `db:"has_tech_spec"`
}

func (s *Storage) ReadTenderProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	_ time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	return s.readTenderProcedures(ctx, settings, nil, true)
}

func (s *Storage) ReadTenderProcedure(
	ctx context.Context,
	key entities.ProcurementKey,
	settings entities.ProcurementFixtureSettings,
	_ time.Time,
) (entities.ProcurementReadProcedure, bool, error) {

	return s.readTenderProcedure(ctx, key, settings, true)
}

// ReadTenderFileAccess reads the card and current qualification used to authorize file requests.
func (s *Storage) ReadTenderFileAccess(
	ctx context.Context, key entities.ProcurementKey, settings entities.ProcurementFixtureSettings,
) (entities.ProcurementReadProcedure, bool, error) {

	return s.readTenderProcedure(ctx, key, settings, false)
}

func (s *Storage) readTenderProcedure(
	ctx context.Context, key entities.ProcurementKey, settings entities.ProcurementFixtureSettings, includeDetails bool,
) (entities.ProcurementReadProcedure, bool, error) {

	procedures, err := s.readTenderProcedures(ctx, settings, &key, includeDetails)
	if err != nil {
		return entities.ProcurementReadProcedure{}, false, err
	}
	if len(procedures) == 0 {
		return entities.ProcurementReadProcedure{}, false, nil
	}
	return procedures[0], true, nil
}

// ReadTenderListProcedures projects only compact fields used by list summaries.
func (s *Storage) ReadTenderListProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	now time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	return s.readTenderListProcedures(ctx, settings, now, nil)
}

func (s *Storage) ReadTenderListPageProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	now time.Time,
	keys []entities.ProcurementKey,
) ([]entities.ProcurementReadProcedure, error) {

	return s.readTenderListProcedures(ctx, settings, now, keys)
}

//nolint:gocognit,funlen // Compact batches are assembled without loading detail payloads.
func (s *Storage) readTenderListProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	_ time.Time,
	keys []entities.ProcurementKey,
) ([]entities.ProcurementReadProcedure, error) {

	rows, err := s.readTenderListBaseRowsForKeys(ctx, settings.QualificationVersion, keys)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !row.SnapshotReady {
			return nil, fmt.Errorf("tender list snapshot is unavailable for %s/%s", row.Source, row.ExternalID)
		}
	}
	documentsByKey := make(map[entities.ProcurementKey]map[string]bool)
	missingDocumentFacts := make([]entities.ProcurementKey, 0)
	for _, row := range rows {
		if row.ListHidden {
			continue
		}
		key := entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID}
		if !row.TechSpecReady {
			missingDocumentFacts = append(missingDocumentFacts, key)
			continue
		}
		var lots []string
		if err = json.Unmarshal(row.TechSpecLots, &lots); err != nil {
			return nil, fmt.Errorf("decoding tender list document facts %s/%s: %w", row.Source, row.ExternalID, err)
		}
		documentsByKey[key] = make(map[string]bool, len(lots))
		for _, lot := range lots {
			documentsByKey[key][lot] = true
		}
	}
	documentFacts, err := s.readTenderListDocumentFacts(ctx, missingDocumentFacts)
	if err != nil {
		return nil, err
	}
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
		if row.ListHidden {
			procedures = append(procedures, entities.ProcurementReadProcedure{Key: key, LastSeen: row.LastSeen})
			continue
		}
		card, cardErr := tenderListCard(row)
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
	if err = s.projectTenderListMatchesForKeys(ctx, byKey, settings, generation, keys); err != nil {
		return nil, err
	}
	if err = s.projectTenderVendorsForKeys(ctx, byKey, settings, generation, keys); err != nil {
		return nil, err
	}
	return procedures, nil
}

//nolint:gocognit,funlen // Batch projection keeps one snapshot and no row-wise reads.
func (s *Storage) readTenderProcedures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	key *entities.ProcurementKey,
	includeDetails bool,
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
		if !includeDetails {
			continue
		}
		for _, admission := range admissionUnits(procedure.Admissions) {
			facts := procedure.Facts[admission.LotID]
			facts.HasTechSpec = qualification.HasTechSpec(procedure.Card, procedureMeta.documents, admission.LotID)
			procedure.Facts[admission.LotID] = facts
		}
	}
	if !includeDetails {
		return procedures, nil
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
	if key != nil {
		for i := range procedures {
			procedure := &procedures[i]
			applyTenderDownloadNames(procedure.Card.Files, meta[procedure.Key].documents)
		}
	}
	return procedures, nil
}

// The read API uses the resolved name while qualification keeps the source label.
func applyTenderDownloadNames(files []entities.ProcurementFile, documents []entities.QualificationDocument) {
	byID := make(map[string]string, len(documents))
	for _, doc := range documents {
		if doc.Object == nil {
			continue
		}
		name := doc.Object.DownloadName
		if name == "" {
			name = entities.ResolveProcurementDownloadName(
				doc.File.Name, "", doc.Object.MediaType, roseltorg.DownloadName(doc.File.URL),
			)
		}
		if name != "" {
			byID[procurementFileID(doc.File)] = name
		}
	}
	for i := range files {
		if name := byID[procurementFileID(files[i])]; name != "" {
			files[i].Name = name
		}
	}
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
			CASE WHEN p.qualification_summary->'observed' IS NOT NULL THEN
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

	return s.readTenderListBaseRowsForKeys(ctx, qualificationVersion, nil)
}

func (s *Storage) readTenderListBaseRowsForKeys(
	ctx context.Context,
	qualificationVersion string,
	keys []entities.ProcurementKey,
) ([]tenderListBaseRow, error) {

	sources, externalIDs := tenderListKeyArrays(keys)

	var rows []tenderListBaseRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH requested AS (
			SELECT * FROM unnest($2::STRING[], $3::STRING[]) AS k(source,external_id)
		)
		SELECT p.source, p.external_id, p.status, p.last_seen,
			coalesce(p.card_hash, '') AS card_version,
			CASE WHEN visibility.hidden THEN NULL ELSE projected.card END AS card,
			coalesce(projected.read->>'contractFormat', 'unknown') AS contract_format,
			coalesce((projected.read->>'separateLots')::BOOL, false) AS separate_lots,
			(coalesce(p.card_hash, '') = '' OR projected.read IS NOT NULL) AS snapshot_ready,
			coalesce(projected.read->'techSpecLots', '[]'::JSONB) AS tech_spec_lots,
			coalesce(projected.read ? 'techSpecLots', false) AS tech_spec_ready,
			coalesce(q.input_version, '') AS input_version,
			coalesce(q.pipeline_version, '') AS qualification_version,
			CASE WHEN NOT visibility.hidden AND p.analysis_pending = false AND q.source IS NOT NULL
				AND ($1 = '' OR q.pipeline_version = $1) AND q.admission IS NOT NULL AND q.retry_at IS NULL
				THEN q.admission ELSE 'null'::JSONB END AS admission,
			p.analysis_pending,
			(p.analysis_pending IS DISTINCT FROM false OR q.source IS NULL
			 OR ($1 <> '' AND q.pipeline_version <> $1) OR q.admission IS NULL OR q.retry_at IS NOT NULL)
			AS qualification_pending,
			false AS card_changed, false AS card_unavailable, visibility.hidden AS list_hidden
		FROM procurement p
		CROSS JOIN LATERAL (
			SELECT p.qualification_summary->'read' AS read,
				coalesce(p.qualification_summary->'read'->'card', p.summary) AS card
		) AS projected
		LEFT JOIN procurement_qualification q
		  ON (q.source, q.external_id) = (p.source, p.external_id)
		CROSS JOIN LATERAL (
			SELECT nullif(projected.card->>'deadline', '') IS NULL OR coalesce((
				p.analysis_pending = false AND q.source IS NOT NULL
				AND ($1 = '' OR q.pipeline_version = $1) AND q.retry_at IS NULL
				AND CASE WHEN jsonb_typeof(q.admission) = 'array'
					THEN jsonb_array_length(q.admission) = 1 ELSE false END
				AND coalesce(q.admission->0->>'state' = 'excluded', false)
				AND coalesce(q.admission->0->>'evaluationState', '') <> 'pending'
			), false) AS hidden
		) AS visibility
		WHERE p.status IN ('open', 'unknown')
		  AND (cardinality($2::STRING[]) = 0 OR EXISTS (
			SELECT 1 FROM requested k WHERE (k.source,k.external_id)=(p.source,p.external_id)
		  ))
		ORDER BY p.source, p.external_id
	`, qualificationVersion, sources, externalIDs)
	if err != nil {
		return nil, fmt.Errorf("projecting tender list procedures: %w", err)
	}
	return rows, nil
}

func tenderListKeyArrays(keys []entities.ProcurementKey) ([]string, []string) {
	sources := make([]string, len(keys))
	externalIDs := make([]string, len(keys))
	for i, key := range keys {
		sources[i], externalIDs[i] = key.Source, key.ExternalID
	}
	return sources, externalIDs
}

func (s *Storage) readTenderListDocumentFacts(
	ctx context.Context,
	keys []entities.ProcurementKey,
) ([]tenderListDocumentFact, error) {

	if len(keys) == 0 {
		return nil, nil
	}
	sources := make([]string, len(keys))
	externalIDs := make([]string, len(keys))
	for i, key := range keys {
		sources[i], externalIDs[i] = key.Source, key.ExternalID
	}
	var rows []tenderListDocumentFact
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH requested AS (
			SELECT * FROM unnest($1::STRING[], $2::STRING[]) AS k(source,external_id)
		), expected AS (
			SELECT p.source, p.external_id,
				coalesce(stored.file->>'lotId', expected.document->>'lotId', '') AS lot_id,
				coalesce(stored.file->>'name', expected.document->>'name', '') AS name
			FROM requested k JOIN procurement p USING (source,external_id)
			CROSS JOIN LATERAL jsonb_array_elements(
				coalesce(p.qualification_summary->'read'->'documents', '[]'::JSONB)
			) AS expected(document)
			LEFT JOIN procurement_file stored
			  ON (stored.source,stored.external_id,stored.file_key) =
			     (p.source,p.external_id,expected.document->>'key') AND stored.active
			WHERE p.status IN ('open', 'unknown')
		), partial_active AS (
			SELECT p.source, p.external_id, coalesce(f.file->>'lotId', '') AS lot_id,
				coalesce(f.file->>'name', '') AS name
			FROM requested k JOIN procurement p USING (source,external_id)
			JOIN procurement_file f ON (f.source,f.external_id) = (p.source,p.external_id)
			WHERE p.status IN ('open', 'unknown') AND f.active
			  AND coalesce((p.qualification_summary->'read'->'card'->>'partial')::BOOL, false)
		), considered AS (
			SELECT * FROM expected UNION ALL SELECT * FROM partial_active
		)
		SELECT source, external_id, lot_id,
			bool_or(
				lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) LIKE '%техническ%'
				OR lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) LIKE '%техзадан%'
				OR lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) ~
				   '(^|[^[:alnum:]])тз([^[:alnum:]]|$)'
			) AS has_tech_spec
		FROM considered
		GROUP BY source, external_id, lot_id
		ORDER BY source, external_id, lot_id
	`, sources, externalIDs)
	if err != nil {
		return nil, fmt.Errorf("projecting tender list document facts: %w", err)
	}
	return rows, nil
}

func tenderListCard(row tenderListBaseRow) (entities.ProcurementCard, error) {
	if row.ListHidden {
		return entities.ProcurementCard{}, nil
	}
	key := entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID}
	var card entities.ProcurementCard
	if err := json.Unmarshal(row.Card, &card); err != nil {
		return entities.ProcurementCard{}, fmt.Errorf("decoding tender list card: %w", err)
	}
	card.Key, card.Status = key, row.Status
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
			document = entities.QualificationDocument{File: file, State: qualificationDocumentMissing}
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
	stable := stableQualificationInput(input)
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

func (s *Storage) projectTenderListMatchesForKeys(
	ctx context.Context,
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	keys []entities.ProcurementKey,
) error {

	sources, externalIDs := tenderListKeyArrays(keys)

	var rows []tenderReadMatchRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH requested AS (
			SELECT * FROM unnest($1::STRING[], $2::STRING[]) AS k(source,external_id)
		)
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
		  AND (cardinality($1::STRING[]) = 0 OR EXISTS (
			SELECT 1 FROM requested k WHERE (k.source,k.external_id)=(m.source,m.external_id)
		  ))
		ORDER BY m.source, m.external_id, m.lot, w.unit
	`, sources, externalIDs)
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
		if !partial && result.State != catalogPositionMatched {
			ready = false
		}
		if result.State != catalogPositionMatched {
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
	return projectTenderVendorRows(procedures, settings, generation, vendors, err)
}

func (s *Storage) projectTenderVendorsForKeys(
	ctx context.Context,
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	keys []entities.ProcurementKey,
) error {

	var vendors []tenderVendorRow
	var err error
	if len(keys) == 0 {
		vendors, err = s.readTenderVendors(ctx, "", "")
	} else {
		vendors, err = s.readTenderVendorsForKeys(ctx, keys)
	}
	return projectTenderVendorRows(procedures, settings, generation, vendors, err)
}

func projectTenderVendorRows(
	procedures map[entities.ProcurementKey]*entities.ProcurementReadProcedure,
	settings entities.ProcurementFixtureSettings,
	generation string,
	vendors []tenderVendorRow,
	err error,
) error {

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

func (s *Storage) readTenderVendorsForKeys(
	ctx context.Context,
	keys []entities.ProcurementKey,
) ([]tenderVendorRow, error) {

	sources, externalIDs := tenderListKeyArrays(keys)
	var vendors []tenderVendorRow
	err := s.connection(ctx).SelectContext(ctx, &vendors, `
		WITH requested AS (
			SELECT * FROM unnest($1::STRING[], $2::STRING[]) AS k(source,external_id)
		)
		SELECT DISTINCT m.source, m.external_id, m.lot, m.version, m.scope, p.vendor_slug
		FROM requested k
		JOIN procurement_match m USING (source,external_id)
		JOIN procurement proc USING (source, external_id)
		JOIN procurement_match_work w USING (source, external_id, lot)
		CROSS JOIN LATERAL jsonb_array_elements(
			coalesce(w.output->'quote'->'components', '[]'::JSONB)
		) AS component
		JOIN catalog_products p ON p.product_id = (component->>'productId')::INT8
		WHERE proc.status IN ('open', 'unknown') AND w.done AND w.reason = '' AND p.vendor_slug <> ''
		ORDER BY m.source, m.external_id, m.lot, p.vendor_slug
	`, sources, externalIDs)
	if err != nil {
		return nil, fmt.Errorf("projecting tender page vendors: %w", err)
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
			SELECT source, max(last_seen) AS updated_at
			FROM procurement
			WHERE source IN (SELECT source FROM procurement_source_state WHERE completed_through IS NULL)
			GROUP BY source
		)
		SELECT s.source,
			coalesce(s.completed_through, f.updated_at, '1970-01-01T00:00:00Z'::TIMESTAMPTZ) AS updated_at,
			s.last_poll_error AS error
		FROM procurement_source_state s
		LEFT JOIN freshness f ON f.source = s.source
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
