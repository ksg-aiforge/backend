//nolint:goconst // SQL allowlist values intentionally stay beside their expressions and cursor mapping.
package cockroach

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const tenderListCursorVersion = 1

type tenderListKeyRow struct {
	Source     string `db:"source"`
	ExternalID string `db:"external_id"`
	Lot        string `db:"lot"`
}

func (row tenderListKeyRow) key() entities.TenderListPageKey {
	return entities.TenderListPageKey{
		ProcurementKey: entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
		Lot:            row.Lot,
	}
}

type tenderListPageRow struct {
	tenderListKeyRow

	Score         *int     `db:"score"`
	DeadlineNano  int64    `db:"deadline_unix_nano"`
	NMC           *float64 `db:"nmc"`
	PublishedNano int64    `db:"published_unix_nano"`
	TitleSort     []byte   `db:"title_sort"`
	VendorSort    *int     `db:"vendor_sort"`
	CustomerSort  []byte   `db:"customer_sort"`
	SourceSort    []byte   `db:"source_sort"`
	StatusRank    int      `db:"status_rank"`
	PaymentRisk   int      `db:"payment_risk"`
	VendorRisk    int      `db:"vendor_risk"`
	Number        string   `db:"number"`
	LotNumber     string   `db:"lot_number"`
}

type tenderListCursor struct {
	Version     int    `json:"v"`
	Fingerprint string `json:"filter"`
	Sort        string `json:"sort"`
	Direction   string `json:"direction"`
	AnchorNow   int64  `json:"anchorNow"`

	Score         *int     `json:"score,omitempty"`
	DeadlineNano  int64    `json:"deadline"`
	NMC           *float64 `json:"nmc,omitempty"`
	PublishedNano *int64   `json:"published,omitempty"`
	TitleSort     []byte   `json:"titleSort,omitempty"`
	VendorSort    *int     `json:"vendorSort,omitempty"`
	CustomerSort  []byte   `json:"customerSort,omitempty"`
	SourceSort    []byte   `json:"sourceSort,omitempty"`
	StatusRank    int      `json:"statusRank,omitempty"`
	PaymentRisk   int      `json:"paymentRisk"`
	VendorRisk    int      `json:"vendorRisk"`
	Number        string   `json:"number"`
	LotNumber     string   `json:"lotNumber"`
	Source        string   `json:"source"`
	ExternalID    string   `json:"externalId"`
	Lot           string   `json:"lot"`
}

type tenderListOrderTerm struct {
	expression string
	direction  string
	value      any
}

func (s *Storage) ReadTenderListPage(
	ctx context.Context,
	request entities.TenderListPageRequest,
) (entities.TenderListPage, error) {

	fingerprint, err := tenderListFilterFingerprint(request)
	if err != nil {
		return entities.TenderListPage{}, err
	}
	var cursor *tenderListCursor
	if request.PageToken != "" {
		cursor, err = decodeTenderListCursor(request.PageToken, request, fingerprint)
		if err != nil {
			return entities.TenderListPage{}, err
		}
		request.Now = time.Unix(0, cursor.AnchorNow).UTC()
	}
	baseSQL, args := tenderListCandidatesSQL(request)
	filters, filterArgs := tenderListFiltersSQL(request)
	args = append(args, filterArgs...)

	countQuery := sqlx.Rebind(sqlx.DOLLAR, baseSQL+" SELECT count(*) FROM candidates "+filters)
	var result entities.TenderListPage
	if err = s.connection(ctx).GetContext(ctx, &result.Total, countQuery, args...); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("counting tender list rows: %w", err)
	}
	if err = s.connection(ctx).GetContext(ctx, &result.UpdatedAt, `
		SELECT coalesce(max(last_seen), '1970-01-01T00:00:00Z'::TIMESTAMPTZ)
		FROM procurement WHERE status IN ('open','unknown')
	`); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("reading tender list freshness: %w", err)
	}

	order := tenderListOrder(request, cursor)
	seekSQL, seekArgs := tenderListSeekSQL(order)
	pageArgs := append(slices.Clone(args), seekArgs...)
	query := baseSQL + ` SELECT source,external_id,lot,score,deadline_unix_nano,nmc,
		effective_published_unix_nano AS published_unix_nano,
		title_sort,effective_vendor_sort AS vendor_sort,customer_sort,source_sort,status_rank,payment_risk,
		effective_vendor_risk AS vendor_risk,number,
		effective_lot_number AS lot_number
		FROM candidates ` + filters + seekSQL + tenderListOrderSQL(order) + " LIMIT ?"
	pageArgs = append(pageArgs, request.PageSize+1)
	if cursor == nil && request.Page > 1 {
		query += " OFFSET ?"
		pageArgs = append(pageArgs, (request.Page-1)*request.PageSize)
	}
	var rows []tenderListPageRow
	if err = s.connection(ctx).SelectContext(
		ctx, &rows, sqlx.Rebind(sqlx.DOLLAR, query), pageArgs...,
	); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("reading tender list page: %w", err)
	}
	if len(rows) > request.PageSize {
		last := rows[request.PageSize-1]
		result.NextPageToken, err = encodeTenderListCursor(last, request, fingerprint)
		if err != nil {
			return entities.TenderListPage{}, err
		}
		rows = rows[:request.PageSize]
	}
	result.Keys = make([]entities.TenderListPageKey, len(rows))
	for i, row := range rows {
		result.Keys[i] = row.key()
	}
	return result, nil
}

func (s *Storage) ReadTenderExportKeys(
	ctx context.Context,
	request entities.TenderListPageRequest,
) ([]entities.TenderListPageKey, error) {

	base, args := tenderListCandidatesSQL(request)
	filters, filterArgs := tenderListFiltersSQL(request)
	args = append(args, filterArgs...)
	order := tenderListOrderSQL(tenderListOrder(request, nil))
	query := sqlx.Rebind(sqlx.DOLLAR, base+" SELECT source,external_id,lot FROM candidates "+filters+order)

	var rows []tenderListKeyRow
	if err := s.connection(ctx).SelectContext(ctx, &rows, query, args...); err != nil {
		return nil, fmt.Errorf("reading tender export keys: %w", err)
	}
	keys := make([]entities.TenderListPageKey, len(rows))
	for i, row := range rows {
		keys[i] = row.key()
	}
	return keys, nil
}

func tenderListCandidatesSQL(request entities.TenderListPageRequest) (string, []any) {
	pending := `(p.analysis_pending IS DISTINCT FROM false OR q.source IS NULL OR
		(? <> '' AND q.pipeline_version <> ?) OR q.admission IS NULL OR q.retry_at IS NOT NULL)`
	args := []any{
		request.QualificationVersion, request.QualificationVersion,
		request.MatchingScope, request.MatchingScope,
	}
	query := `WITH state AS (
		SELECT u.*, p.last_seen, q.input_version,
			(u.match_input_version=q.input_version AND current_match.source IS NOT NULL
			 AND root.done AND root.reason='') AS match_current,
			CASE WHEN u.match_input_version=q.input_version AND current_match.source IS NOT NULL
				AND root.done AND root.reason='' THEN u.payment_kind ELSE 'unknown' END AS current_payment_kind,
			CASE WHEN u.match_input_version=q.input_version AND current_match.source IS NOT NULL
				AND root.done AND root.reason='' THEN u.payment_days END AS current_payment_days,
			` + pending + ` OR coalesce(jsonb_array_length(q.admission),0)=0
			 OR u.admission_state IS NULL AS procedure_pending
		FROM procurement_list_unit u
		JOIN procurement p USING (source,external_id)
		LEFT JOIN procurement_qualification q USING (source,external_id)
		LEFT JOIN procurement_match current_match
			ON (current_match.source,current_match.external_id,current_match.lot)=(u.source,u.external_id,u.lot)
			AND (?='' OR current_match.scope=?)
		LEFT JOIN procurement_match_work root ON
			(root.source,root.external_id,root.lot,root.unit)=
			(current_match.source,current_match.external_id,current_match.lot,'')
		WHERE p.status IN ('open','unknown')
	), vendor_values AS (
		SELECT DISTINCT u.source,u.external_id,u.lot,
			CASE WHEN product.vendor_slug IN (
				'astra_rusbitech','contentai','cryptopro','cyberprotect','drweb','kaspersky','pro32',
				'usergate','yandex','basalt_spo','positive_technologies','redsoft','other'
			) THEN product.vendor_slug ELSE 'other' END AS vendor
		FROM procurement_list_unit u
		CROSS JOIN LATERAL unnest(u.vendor_product_ids) AS ids(product_id)
		JOIN catalog_products product ON product.product_id=ids.product_id
		WHERE product.vendor_slug<>''
	), vendor_rows AS (
		SELECT source,external_id,lot,array_agg(vendor ORDER BY vendor) AS vendors
		FROM vendor_values GROUP BY source,external_id,lot
	), projected AS (
		SELECT state.*,
			CASE WHEN procedure_pending OR NOT match_current THEN '{}'::STRING[]
				ELSE coalesce(vendor_rows.vendors,'{}'::STRING[]) END AS effective_vendors,
			CASE WHEN procedure_pending OR NOT match_current OR cardinality(vendor_rows.vendors)=0 THEN NULL
				ELSE ` + tenderVendorSortRankSQL("vendor_rows.vendors[1]") + ` END AS effective_vendor_sort,
			CASE WHEN procedure_pending OR NOT match_current OR cardinality(vendor_rows.vendors)=0
				OR 'other'=ANY(vendor_rows.vendors)
				THEN 1 ELSE 0 END AS effective_vendor_risk,
			CASE WHEN procedure_pending THEN 'unknown' ELSE current_payment_kind END AS effective_payment_kind,
			(procedure_pending OR coalesce(evaluation_state,'')='pending') AS processing,
			CASE WHEN procedure_pending OR coalesce(evaluation_state,'')='pending' THEN 'processing'
				ELSE 'new' END AS public_status,
			CASE WHEN NOT procedure_pending AND coalesce(evaluation_state,'')<>'pending'
				AND admission_state='admitted' THEN
				(CASE WHEN current_payment_kind='prepay' THEN 1 ELSE 0 END +
				 CASE WHEN contract_format='by_invoice' THEN 1 ELSE 0 END +
				 CASE WHEN has_tech_spec=false THEN 1 ELSE 0 END)
			END AS score
		FROM state LEFT JOIN vendor_rows USING(source,external_id,lot)
		WHERE NOT (NOT procedure_pending AND coalesce(evaluation_state,'')<>'pending'
			AND admission_state='excluded')
	), candidates AS (
		SELECT projected.*, coalesce(published_unix_nano,
			(extract(epoch FROM last_seen)*1000000000)::INT8) AS effective_published_unix_nano,
			CASE WHEN effective_payment_kind='prepay' THEN 0
				WHEN effective_payment_kind='postpay' AND current_payment_days<=7 THEN 1
				WHEN effective_payment_kind='postpay' AND current_payment_days IS NOT NULL THEN 2 ELSE 3 END AS payment_risk,
			CASE public_status WHEN 'processing' THEN 0 WHEN 'new' THEN 1 ELSE 8 END AS status_rank,
			coalesce(lot_number,'') AS effective_lot_number
		FROM projected
	)`
	return query, args
}

func tenderListFiltersSQL(request entities.TenderListPageRequest) (string, []any) {
	conditions := []string{"true"}
	args := make([]any, 0, 12)
	if value := strings.ToLower(strings.TrimSpace(request.Text)); value != "" {
		conditions, args = append(conditions, "strpos(search_text,?)>0"), append(args, value)
	}
	if len(request.Sources) > 0 {
		conditions, args = append(conditions, "public_source=ANY(?::STRING[])"), append(args, request.Sources)
	}
	if len(request.Statuses) > 0 {
		conditions, args = append(conditions, "public_status=ANY(?::STRING[])"), append(args, request.Statuses)
	}
	if !request.IncludeArchived {
		conditions = append(conditions, "deadline_unix_nano + ? > ?")
		args = append(args, int64(30*24*time.Hour), request.Now.UnixNano())
	}
	if request.DeadlineFrom != nil {
		conditions, args = append(conditions, "deadline_unix_nano>=?"), append(args, request.DeadlineFrom.UnixNano())
	}
	if request.DeadlineTo != nil {
		conditions, args = append(conditions, "deadline_unix_nano<=?"), append(args, request.DeadlineTo.UnixNano())
	}
	if request.NMCMin != nil {
		conditions, args = append(conditions, "nmc>=?"), append(args, *request.NMCMin)
	}
	if request.NMCMax != nil {
		conditions, args = append(conditions, "nmc<=?"), append(args, *request.NMCMax)
	}
	if len(request.Vendors) > 0 {
		conditions, args = append(conditions, "effective_vendors && ?::STRING[]"), append(args, request.Vendors)
	}
	if len(request.Scores) > 0 {
		conditions = append(conditions, "coalesce(score::STRING,'none')=ANY(?::STRING[])")
		args = append(args, request.Scores)
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

func tenderListOrder(request entities.TenderListPageRequest, cursor *tenderListCursor) []tenderListOrderTerm {
	terms := make([]tenderListOrderTerm, 0, 16)
	value := func(get func(*tenderListCursor) any) any {
		if cursor == nil {
			return nil
		}
		return get(cursor)
	}
	if request.Sort.Key != "" && request.Sort.Key != "offer" {
		expr, nullable := tenderListSortExpression(request.Sort.Key)
		direction := tenderListSortDirection(request.Sort.Direction)
		if nullable {
			terms = append(terms, tenderListOrderTerm{
				expression: "CASE WHEN " + expr + " IS NULL THEN 1 ELSE 0 END", direction: "ASC",
				value: tenderListCursorNullRank(cursor, request.Sort.Key),
			})
			if cursor == nil || tenderListCursorSortValue(cursor, request.Sort.Key) != nil {
				terms = append(terms, tenderListOrderTerm{
					expression: expr, direction: direction,
					value: tenderListCursorSortValue(cursor, request.Sort.Key),
				})
			}
		} else {
			terms = append(terms, tenderListOrderTerm{
				expression: expr, direction: direction,
				value: tenderListCursorSortValue(cursor, request.Sort.Key),
			})
		}
	}
	return append(
		terms,
		tenderListOrderTerm{
			"coalesce(score,-1)", "DESC", value(func(c *tenderListCursor) any { return scoreValue(c.Score) }),
		},
		tenderListOrderTerm{"payment_risk", "ASC", value(func(c *tenderListCursor) any { return c.PaymentRisk })},
		tenderListOrderTerm{
			"effective_vendor_risk", "ASC", value(func(c *tenderListCursor) any { return c.VendorRisk }),
		},
		tenderListOrderTerm{
			"coalesce(nmc,-1)", "DESC", value(func(c *tenderListCursor) any { return nmcValue(c.NMC) }),
		},
		tenderListOrderTerm{
			"deadline_unix_nano", "ASC", value(func(c *tenderListCursor) any { return c.DeadlineNano }),
		},
		tenderListOrderTerm{"source", "ASC", value(func(c *tenderListCursor) any { return c.Source })},
		tenderListOrderTerm{"number", "ASC", value(func(c *tenderListCursor) any { return c.Number })},
		tenderListOrderTerm{"effective_lot_number", "ASC", value(func(c *tenderListCursor) any { return c.LotNumber })},
		tenderListOrderTerm{"external_id", "ASC", value(func(c *tenderListCursor) any { return c.ExternalID })},
		tenderListOrderTerm{"lot", "ASC", value(func(c *tenderListCursor) any { return c.Lot })},
	)
}

func tenderListSortExpression(key string) (string, bool) {
	switch key {
	case "score":
		return "score", true
	case "deadline":
		return "deadline_unix_nano", false
	case "nmc":
		return "nmc", true
	case "offer":
		return "0", false
	case "published":
		return "effective_published_unix_nano", false
	case "title":
		return "title_sort", false
	case "vendor":
		return "effective_vendor_sort", true
	case "customer":
		return "customer_sort", false
	case "source":
		return "source_sort", false
	case "status":
		return "status_rank", false
	default:
		return "source", false
	}
}

func tenderListSortDirection(value string) string {
	if value == "desc" {
		return "DESC"
	}
	return "ASC"
}

func tenderListOrderSQL(terms []tenderListOrderTerm) string {
	parts := make([]string, len(terms))
	for i, term := range terms {
		parts[i] = term.expression + " " + term.direction
	}
	return " ORDER BY " + strings.Join(parts, ",")
}

func tenderListSeekSQL(terms []tenderListOrderTerm) (string, []any) {
	if len(terms) == 0 || terms[0].value == nil {
		return "", nil
	}
	parts := make([]string, 0, len(terms))
	args := make([]any, 0, len(terms)*(len(terms)+1)/2)
	equal := make([]string, 0, len(terms))
	for _, term := range terms {
		operator := ">"
		if term.direction == "DESC" {
			operator = "<"
		}
		parts = append(parts, "("+strings.Join(append(slices.Clone(equal), term.expression+operator+"?"), " AND ")+")")
		for _, previous := range terms[:len(equal)] {
			args = append(args, previous.value)
		}
		args = append(args, term.value)
		equal = append(equal, term.expression+" IS NOT DISTINCT FROM ?")
	}
	return " AND (" + strings.Join(parts, " OR ") + ")", args
}

func tenderListFilterFingerprint(request entities.TenderListPageRequest) (string, error) {
	canonical := request
	canonical.Page, canonical.PageSize, canonical.PageToken = 0, 0, ""
	canonical.Now = time.Time{}
	canonical.Sources = sortedClone(canonical.Sources)
	canonical.Statuses = sortedClone(canonical.Statuses)
	canonical.Scores = sortedClone(canonical.Scores)
	canonical.Vendors = sortedClone(canonical.Vendors)
	data, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encoding tender list filter fingerprint: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func sortedClone(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	return result
}

func encodeTenderListCursor(
	row tenderListPageRow,
	request entities.TenderListPageRequest,
	fingerprint string,
) (string, error) {

	cursor := tenderListCursor{
		Version: tenderListCursorVersion, Fingerprint: fingerprint,
		Sort: request.Sort.Key, Direction: request.Sort.Direction, AnchorNow: request.Now.UnixNano(),
		Score: row.Score, DeadlineNano: row.DeadlineNano, NMC: row.NMC,
		PaymentRisk: row.PaymentRisk,
		VendorRisk:  row.VendorRisk, Number: row.Number, LotNumber: row.LotNumber,
		Source: row.Source, ExternalID: row.ExternalID, Lot: row.Lot,
	}
	switch request.Sort.Key {
	case "published":
		cursor.PublishedNano = &row.PublishedNano
	case "title":
		cursor.TitleSort = row.TitleSort
	case "vendor":
		cursor.VendorSort = row.VendorSort
	case "customer":
		cursor.CustomerSort = row.CustomerSort
	case "source":
		cursor.SourceSort = row.SourceSort
	case "status":
		cursor.StatusRank = row.StatusRank
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encoding tender list page token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeTenderListCursor(
	token string,
	request entities.TenderListPageRequest,
	fingerprint string,
) (*tenderListCursor, error) {

	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed encoding", storage.ErrInvalidPageToken)
	}
	var cursor tenderListCursor
	if err = json.Unmarshal(data, &cursor); err != nil {
		return nil, fmt.Errorf("%w: malformed payload", storage.ErrInvalidPageToken)
	}
	if cursor.Version != tenderListCursorVersion || cursor.Fingerprint != fingerprint ||
		cursor.Sort != request.Sort.Key || cursor.Direction != request.Sort.Direction ||
		cursor.Source == "" || cursor.ExternalID == "" || cursor.AnchorNow == 0 ||
		!tenderListCursorShapeValid(cursor) {

		return nil, fmt.Errorf("%w: token does not match the request", storage.ErrInvalidPageToken)
	}
	return &cursor, nil
}

func tenderListCursorShapeValid(cursor tenderListCursor) bool {
	switch cursor.Sort {
	case "published":
		return cursor.PublishedNano != nil
	case "title":
		return len(cursor.TitleSort) > 0
	case "customer":
		return len(cursor.CustomerSort) > 0
	case "source":
		return len(cursor.SourceSort) > 0
	default:
		return true
	}
}

func tenderListCursorNullRank(cursor *tenderListCursor, key string) any {
	if cursor == nil {
		return nil
	}
	if tenderListCursorSortValue(cursor, key) == nil {
		return 1
	}
	return 0
}

func tenderListCursorSortValue(cursor *tenderListCursor, key string) any {
	if cursor == nil {
		return nil
	}
	switch key {
	case "score":
		if cursor.Score == nil {
			return nil
		}
		return *cursor.Score
	case "deadline":
		return cursor.DeadlineNano
	case "nmc":
		if cursor.NMC == nil {
			return nil
		}
		return *cursor.NMC
	case "offer":
		return 0
	case "published":
		if cursor.PublishedNano == nil {
			return nil
		}
		return *cursor.PublishedNano
	case "title":
		return cursor.TitleSort
	case "vendor":
		if cursor.VendorSort == nil {
			return nil
		}
		return *cursor.VendorSort
	case "customer":
		return cursor.CustomerSort
	case "source":
		return cursor.SourceSort
	case "status":
		return cursor.StatusRank
	default:
		return 0
	}
}

func scoreValue(value *int) int {
	if value == nil {
		return -1
	}
	return *value
}

func nmcValue(value *float64) float64 {
	if value == nil {
		return -1
	}
	return *value
}

func tenderVendorSortRankSQL(expression string) string {
	return `CASE ` + expression + `
		WHEN 'basalt_spo' THEN 0 WHEN 'other' THEN 1 WHEN 'cyberprotect' THEN 2
		WHEN 'cryptopro' THEN 3 WHEN 'redsoft' THEN 4 WHEN 'yandex' THEN 5
		WHEN 'astra_rusbitech' THEN 6 WHEN 'contentai' THEN 7 WHEN 'drweb' THEN 8
		WHEN 'kaspersky' THEN 9 WHEN 'positive_technologies' THEN 10
		WHEN 'pro32' THEN 11 WHEN 'usergate' THEN 12 ELSE 1 END`
}
