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
	WithoutNMC   bool                        `db:"without_nmc"`
	ProductState entities.TenderProductState `db:"product_state"`
	Source       string                      `db:"source"`
	ExternalID   string                      `db:"external_id"`
	Lot          string                      `db:"lot"`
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
	var result entities.TenderListPage
	projectionFingerprint := tenderListSettingsFingerprint(request.QualificationVersion, request.MatchingScope)
	var prepared bool
	if err = s.connection(ctx).GetContext(ctx, &prepared, `
		SELECT EXISTS (SELECT 1 FROM procurement_list_projection
			WHERE singleton AND prepared AND fingerprint=$1)
	`, projectionFingerprint); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("checking tender list projection: %w", err)
	}
	if !prepared {
		return entities.TenderListPage{}, storage.ErrTenderListNotPrepared
	}
	if err = s.connection(ctx).GetContext(ctx, &result.UpdatedAt, `
		SELECT coalesce(max(last_seen), '1970-01-01T00:00:00Z'::TIMESTAMPTZ)
		FROM procurement WHERE status IN ('open','unknown')
	`); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("reading tender list freshness: %w", err)
	}

	query, pageArgs := buildTenderListPageSQL(request, cursor)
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
	result.ProductStates = make(map[entities.ProcurementKey]entities.TenderProductState, len(rows))
	result.WithoutNMC = make(map[entities.TenderListPageKey]bool)
	for i, row := range rows {
		result.Keys[i] = row.key()
		result.ProductStates[result.Keys[i].ProcurementKey] = row.ProductState
		if row.WithoutNMC {
			result.WithoutNMC[result.Keys[i]] = true
		}
	}
	return result, nil
}

func (s *Storage) CountTenderList(
	ctx context.Context,
	request entities.TenderListPageRequest,
) (int64, error) {

	query, args := tenderListCountSQL(request)
	var total int64
	if err := s.connection(ctx).GetContext(ctx, &total, sqlx.Rebind(sqlx.DOLLAR, query), args...); err != nil {
		return 0, fmt.Errorf("counting tender list: %w", err)
	}
	return total, nil
}

func tenderListCountSQL(request entities.TenderListPageRequest) (string, []any) {
	filters, args := tenderListProjectionFiltersSQL(request)
	return "SELECT count(*) FROM procurement_list_unit WHERE list_visible" + filters, args
}

func tenderListPageSQL(request entities.TenderListPageRequest) (string, []any) {
	return buildTenderListPageSQL(request, nil)
}

func buildTenderListPageSQL(
	request entities.TenderListPageRequest,
	cursor *tenderListCursor,
) (string, []any) {

	query, args := tenderListProjectionSQL(request, true)
	order := tenderListOrder(request, cursor)
	if cursor != nil && request.Sort.Key == "" {
		query += ` AND (list_queue_score,list_payment_risk,list_vendor_risk,list_queue_nmc,deadline_unix_nano,
			source,number,list_lot_number,external_id,lot)>(?,?,?,?,?,?,?,?,?,?)`
		args = append(args, queueScoreValue(cursor.Score), cursor.PaymentRisk, cursor.VendorRisk,
			queueNMCValue(cursor.NMC), cursor.DeadlineNano, cursor.Source, cursor.Number,
			cursor.LotNumber, cursor.ExternalID, cursor.Lot)
	} else {
		seekSQL, seekArgs := tenderListSeekSQL(order)
		query += seekSQL
		args = append(args, seekArgs...)
	}
	query += tenderListOrderSQL(order) + " LIMIT ?"
	args = append(args, request.PageSize+1)
	if cursor == nil && request.Page > 1 {
		query += " OFFSET ?"
		args = append(args, (request.Page-1)*request.PageSize)
	}
	return query, args
}

func (s *Storage) ReadTenderExportPage(
	ctx context.Context,
	request entities.TenderListPageRequest,
) (entities.TenderListPage, error) {

	query, args := tenderListProjectionSQL(request, false)
	query += tenderListOrderSQL(tenderListOrder(request, nil))
	var rows []tenderListKeyRow
	if err := s.connection(ctx).SelectContext(ctx, &rows, sqlx.Rebind(sqlx.DOLLAR, query), args...); err != nil {
		return entities.TenderListPage{}, fmt.Errorf("reading tender export page: %w", err)
	}
	page := entities.TenderListPage{
		Keys:          make([]entities.TenderListPageKey, len(rows)),
		ProductStates: make(map[entities.ProcurementKey]entities.TenderProductState, len(rows)),
		WithoutNMC:    make(map[entities.TenderListPageKey]bool),
	}
	for i, row := range rows {
		page.Keys[i] = row.key()
		page.ProductStates[page.Keys[i].ProcurementKey] = row.ProductState
		if row.WithoutNMC {
			page.WithoutNMC[page.Keys[i]] = true
		}
	}
	return page, nil
}

func tenderListProjectionSQL(request entities.TenderListPageRequest, detailed bool) (string, []any) {
	columns := `source,external_id,lot,
		CASE WHEN list_product_scope=? THEN list_product_state ELSE ? END AS product_state,
		coalesce(list_nmc_state='absent',false) AS without_nmc`
	selectArgs := []any{request.MatchingScope, entities.TenderProductsNotCalculated}
	if detailed {
		columns += `,list_score AS score,deadline_unix_nano,nmc,
			list_published_unix_nano AS published_unix_nano,title_sort,list_vendor_sort AS vendor_sort,
			customer_sort,source_sort,list_status_rank AS status_rank,list_payment_risk AS payment_risk,
			list_vendor_risk AS vendor_risk,number,list_lot_number AS lot_number`
	}
	query := "SELECT " + columns + " FROM procurement_list_unit WHERE list_visible"
	filters, args := tenderListProjectionFiltersSQL(request)
	return query + filters, append(selectArgs, args...)
}

func tenderListProjectionFiltersSQL(request entities.TenderListPageRequest) (string, []any) {
	conditions := []string{"admission_state='admitted'", "list_nmc_state IN ('known','absent')"}
	if request.IncludeUnconfirmedSoftware {
		conditions = append(conditions, "list_software_verdict IS DISTINCT FROM 'no'")
	} else {
		conditions = append(conditions, "list_software_verdict='yes'")
	}
	args := make([]any, 0, 12)
	if request.HideUnmatchedProducts && request.MatchingScope != "" {
		conditions = append(conditions, "(list_product_scope<>? OR list_product_state<>?)")
		args = append(args, request.MatchingScope, entities.TenderProductsNotFound)
	}
	if value := strings.ToLower(strings.TrimSpace(request.Text)); value != "" {
		conditions, args = append(conditions, "strpos(search_text,?)>0"), append(args, value)
	}
	if len(request.Sources) > 0 {
		conditions, args = append(conditions, "public_source=ANY(?::STRING[])"), append(args, request.Sources)
	}
	if len(request.Statuses) > 0 {
		conditions, args = append(conditions, "list_public_status=ANY(?::STRING[])"), append(args, request.Statuses)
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
		conditions, args = append(conditions, "list_vendors && ?::STRING[]"), append(args, request.Vendors)
	}
	if len(request.Scores) > 0 {
		conditions = append(conditions, "coalesce(list_score::STRING,'none')=ANY(?::STRING[])")
		args = append(args, request.Scores)
	}
	return " AND " + strings.Join(conditions, " AND "), args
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
			"list_queue_score", "ASC", value(func(c *tenderListCursor) any { return queueScoreValue(c.Score) }),
		},
		tenderListOrderTerm{"list_payment_risk", "ASC", value(func(c *tenderListCursor) any { return c.PaymentRisk })},
		tenderListOrderTerm{
			"list_vendor_risk", "ASC", value(func(c *tenderListCursor) any { return c.VendorRisk }),
		},
		tenderListOrderTerm{
			"list_queue_nmc", "ASC", value(func(c *tenderListCursor) any { return queueNMCValue(c.NMC) }),
		},
		tenderListOrderTerm{
			"deadline_unix_nano", "ASC", value(func(c *tenderListCursor) any { return c.DeadlineNano }),
		},
		tenderListOrderTerm{"source", "ASC", value(func(c *tenderListCursor) any { return c.Source })},
		tenderListOrderTerm{"number", "ASC", value(func(c *tenderListCursor) any { return c.Number })},
		tenderListOrderTerm{"list_lot_number", "ASC", value(func(c *tenderListCursor) any { return c.LotNumber })},
		tenderListOrderTerm{"external_id", "ASC", value(func(c *tenderListCursor) any { return c.ExternalID })},
		tenderListOrderTerm{"lot", "ASC", value(func(c *tenderListCursor) any { return c.Lot })},
	)
}

func tenderListSortExpression(key string) (string, bool) {
	switch key {
	case "score":
		return "list_score", true
	case "deadline":
		return "deadline_unix_nano", false
	case "nmc":
		return "nmc", true
	case "offer":
		return "0", false
	case "published":
		return "list_published_unix_nano", false
	case "title":
		return "title_sort", false
	case "vendor":
		return "list_vendor_sort", true
	case "customer":
		return "customer_sort", false
	case "source":
		return "source_sort", false
	case "status":
		return "list_status_rank", false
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

func queueScoreValue(value *int) int {
	if value == nil {
		return 1
	}
	return -*value
}

func queueNMCValue(value *float64) float64 {
	if value == nil {
		return 1
	}
	return -*value
}
