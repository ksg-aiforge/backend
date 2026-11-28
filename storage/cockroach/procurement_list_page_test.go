package cockroach

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestTenderListOrderUsesAllowlistedExpressionsAndNoOrdinals(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"", "score", "deadline", "nmc", "offer", "published", "title", "vendor", "customer", "source", "status",
	} {
		for _, direction := range []string{"asc", "desc"} {
			request := entities.TenderListPageRequest{Sort: entities.TenderListSort{Key: key, Direction: direction}}
			order := tenderListOrderSQL(tenderListOrder(request, nil))
			require.NotContains(t, order, "ORDER BY 0")
			require.NotContains(t, order, " 2 ASC")
			require.NotContains(t, order, ";")
		}
	}

	request := entities.TenderListPageRequest{
		Sort: entities.TenderListSort{Key: "title", Direction: "desc; DROP TABLE procurement"},
	}
	require.NotContains(t, tenderListOrderSQL(tenderListOrder(request, nil)), "DROP")
}

func TestTenderListCustomOrdersEndWithUniqueLotKey(t *testing.T) {
	t.Parallel()

	cursor := &tenderListCursor{Source: "tektorg", ExternalID: "same", Lot: "lot-b"}
	for _, key := range []string{
		"score", "deadline", "nmc", "offer", "published", "title", "vendor", "customer", "source", "status",
	} {
		for _, direction := range []string{"asc", "desc"} {
			terms := tenderListOrder(entities.TenderListPageRequest{
				Sort: entities.TenderListSort{Key: key, Direction: direction},
			}, cursor)
			require.Equal(t, "lot", terms[len(terms)-1].expression, key+":"+direction)
			require.Equal(t, "lot-b", terms[len(terms)-1].value, key+":"+direction)
		}
	}
}

func TestTenderListCursorBindsFilterAndContainsOnlyActiveSortKeys(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)
	request := entities.TenderListPageRequest{
		Text: "literal%_", Sources: []string{"tektorg"}, Page: 1, PageSize: 50, Now: now,
		Sort: entities.TenderListSort{Key: "title", Direction: "asc"},
	}
	fingerprint, err := tenderListFilterFingerprint(request)
	require.NoError(t, err)
	row := tenderListPageRow{
		tenderListKeyRow: tenderListKeyRow{
			Source:     "tektorg",
			ExternalID: "42",
			Lot:        "lot",
		},
		DeadlineNano:  now.Add(time.Hour).UnixNano(),
		PublishedNano: now.UnixNano(),
		TitleSort:     []byte{1, 2, 3},
		CustomerSort:  []byte{4, 5, 6},
		SourceSort:    []byte{7, 8, 9},
		PaymentRisk:   3,
		VendorRisk:    1,
		Number:        "N",
		LotNumber:     "L",
	}
	token, err := encodeTenderListCursor(row, request, fingerprint)
	require.NoError(t, err)
	require.Less(t, len(token), 800)

	cursor, err := decodeTenderListCursor(token, request, fingerprint)
	require.NoError(t, err)
	require.Equal(t, row.TitleSort, cursor.TitleSort)
	require.Empty(t, cursor.CustomerSort)
	require.Empty(t, cursor.SourceSort)

	changed := request
	changed.Text = "other"
	changedFingerprint, err := tenderListFilterFingerprint(changed)
	require.NoError(t, err)
	_, err = decodeTenderListCursor(token, changed, changedFingerprint)
	require.ErrorIs(t, err, storage.ErrInvalidPageToken)
}

func TestTenderListFilterTreatsSearchWildcardsLiterally(t *testing.T) {
	t.Parallel()

	query, args := tenderListProjectionFiltersSQL(entities.TenderListPageRequest{Text: "  100%_Ready  "})
	require.Contains(t, query, "strpos(search_text,?)>0")
	require.NotContains(t, strings.ToLower(query), " like ")
	require.Equal(t, "100%_ready", args[0])
}

func TestDecodeTenderListCursorRejectsMalformedToken(t *testing.T) {
	t.Parallel()

	request := entities.TenderListPageRequest{}
	_, err := decodeTenderListCursor("not-base64!", request, "fingerprint")
	require.ErrorIs(t, err, storage.ErrInvalidPageToken)
}

func TestTenderListCursorNullableSortValuesUseSQLNullRank(t *testing.T) {
	t.Parallel()

	cursor := &tenderListCursor{}
	for _, key := range []string{"score", "nmc", "vendor"} {
		require.Nil(t, tenderListCursorSortValue(cursor, key), key)
		require.Equal(t, 1, tenderListCursorNullRank(cursor, key), key)
	}
	score, nmc, vendor := 0, 0.0, 0
	cursor.Score, cursor.NMC, cursor.VendorSort = &score, &nmc, &vendor
	for _, key := range []string{"score", "nmc", "vendor"} {
		require.NotNil(t, tenderListCursorSortValue(cursor, key), key)
		require.Equal(t, 0, tenderListCursorNullRank(cursor, key), key)
	}
}

func TestTenderListDefaultPageUsesPreparedRangeWithoutCountOrDomainJoins(t *testing.T) {
	t.Parallel()

	query, args := tenderListPageSQL(entities.TenderListPageRequest{
		Page: 1, PageSize: 50, Now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
	})
	normalized := strings.ToLower(query)
	require.NotContains(t, normalized, "count(")
	require.NotContains(t, normalized, "procurement_qualification")
	require.NotContains(t, normalized, "procurement_match")
	require.NotContains(t, normalized, "catalog_products")
	require.NotContains(t, normalized, "with candidates")
	require.Contains(t, normalized, "from procurement_list_unit")
	require.Contains(t, normalized, "where list_visible")
	require.Contains(t, normalized,
		"order by list_queue_score asc,list_payment_risk asc,list_vendor_risk asc,list_queue_nmc asc")
	require.Contains(t, normalized, "limit ?")
	require.Equal(t, 51, args[len(args)-1])
}

func TestTenderListCountUsesOnlySharedProjectionFilters(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	request := entities.TenderListPageRequest{
		Text: "license", Sources: []string{"tektorg"}, Statuses: []string{"new"}, Scores: []string{"3"},
		Vendors: []string{"kaspersky"}, DeadlineFrom: &from, NMCMin: floatPointer(10),
		Sort: entities.TenderListSort{Key: "title", Direction: "desc"}, Page: 9, PageSize: 1, PageToken: "ignored",
	}
	filters, filterArgs := tenderListProjectionFiltersSQL(request)
	query, args := tenderListCountSQL(request)
	require.Equal(t, "SELECT count(*) FROM procurement_list_unit WHERE list_visible"+filters, query)
	require.Equal(t, filterArgs, args)
	require.NotContains(t, strings.ToLower(query), " order by ")
	require.NotContains(t, strings.ToLower(query), " limit ")
	require.NotContains(t, strings.ToLower(query), " join ")
}

func floatPointer(value float64) *float64 { return &value }
