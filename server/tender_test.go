package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"git.limits.run/ksg/ai_forge/backend/entities"
	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type tenderReader struct {
	query      manager.TenderReadQuery
	list       manager.TenderReadResult
	detail     manager.TenderDetail
	found      bool
	err        error
	userName   string
	feed       []manager.TenderFeedEntry
	exportRows []manager.TenderExportRow
	files      map[string]entities.TenderReadFile
	count      int32
}

func (r *tenderReader) Count(
	_ context.Context,
	_ time.Time,
	query manager.TenderReadQuery,
) (int32, error) {

	r.query = query
	return r.count, r.err
}

func (r *tenderReader) GetFile(
	_ context.Context,
	_ time.Time,
	id, fileID string,
) (entities.TenderReadFile, bool, error) {

	file, ok := r.files[id+"/"+fileID]
	return file, ok, r.err
}

func (r *tenderReader) List(
	ctx context.Context,
	_ time.Time,
	query manager.TenderReadQuery,
) (manager.TenderReadResult, error) {

	r.query = query
	r.userName = UserName(ctx)
	return r.list, r.err
}

func (r *tenderReader) Get(context.Context, time.Time, string) (manager.TenderDetail, bool, error) {
	return r.detail, r.found, r.err
}

func (r *tenderReader) ListComments(
	_ context.Context, _ time.Time, id string,
) ([]manager.TenderFeedEntry, bool, error) {

	return r.feed, id == "id-1", nil
}

func (r *tenderReader) AddComment(
	_ context.Context, now time.Time, id, text, author string,
) (manager.TenderDetail, bool, error) {

	if id != "id-1" {
		return manager.TenderDetail{}, false, nil
	}
	r.feed = append(r.feed, manager.TenderFeedEntry{
		ID: "comment-1", Kind: "comment", AuthorName: author, CreatedAt: now, Text: text,
	})
	r.detail.CommentsCount = len(r.feed)
	return r.detail, true, nil
}

func TestTenderCommentsGatewayReadsFeedAndReturnsUpdatedCount(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := &tenderReader{detail: manager.TenderDetail{
		TenderSummary: transportSummary(now),
		Now:           now,
	}}
	_, handler := testTenderHandler(t, reader, now)
	const commentsPath = "/api/v1/tenders/id-1/comments"
	const missingPath = "/api/v1/tenders/missing/comments"
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-User-Name", url.QueryEscape("Иван Иванов"))
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}

	empty := request(http.MethodGet, commentsPath, "")
	require.Equal(t, http.StatusOK, empty.Code)
	require.JSONEq(t, `{"items":[]}`, empty.Body.String())
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, missingPath, "").Code)
	require.Equal(t, http.StatusBadRequest, request(http.MethodPost, commentsPath, `{"text":"   "}`).Code)
	require.Equal(t, http.StatusNotFound, request(http.MethodPost, missingPath, `{"text":"test"}`).Code)

	created := request(http.MethodPost, commentsPath, `{"text":"  Проверить лицензию  "}`)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	reply := decodeJSON(t, io.NopCloser(created.Body))
	require.InDelta(t, 1, reply["commentsCount"], 0)
	require.Empty(t, reply["comments"])

	feed := request(http.MethodGet, commentsPath, "")
	require.Equal(t, http.StatusOK, feed.Code)
	require.JSONEq(t, `{"items":[{
        "id":"comment-1","kind":"comment","authorName":"Иван Иванов",
        "createdAt":"2026-11-28T12:00:00Z","text":"Проверить лицензию"
    }]}`, feed.Body.String())
}

func TestTenderGatewaySharesUnconfirmedSoftwareFilter(t *testing.T) {
	reader := &tenderReader{}
	_, handler := testTenderHandler(t, reader, time.Now())

	for _, path := range []string{"/api/v1/tenders", "/api/v1/tenders/count"} {
		request := httptest.NewRequestWithContext(
			t.Context(), http.MethodGet, path+"?includeUnconfirmedSoftware=true", nil,
		)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.True(t, reader.query.IncludeUnconfirmedSoftware, path)
	}
}

func TestTenderGatewayUsesGeneratedRoutesAndFrontendJSON(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	summary := transportSummary(now)
	reader := &tenderReader{
		list: manager.TenderReadResult{
			Items: []manager.TenderSummary{summary}, UpdatedAt: now.Add(-time.Minute),
			Sources: []manager.TenderSourceStatus{}, Now: now, NextPageToken: "next-cursor",
		},
		detail: manager.TenderDetail{
			TenderSummary: summary,
			Items: []manager.TenderItem{
				{Name: "Unmatched license", Qty: 1, Unit: "pc"},
				{
					Name: "Matched license", Qty: 2, Unit: "pc",
					CatalogMatch: &manager.TenderCatalogMatch{
						SKU: "SKU-1", Name: "Catalog license", PriceRub: 1234.5,
					},
				},
			},
			Files: []manager.TenderFile{},
			Proposal: manager.TenderProposal{System: manager.TenderProposalDraft{
				Rows: []manager.TenderProposalRow{}, Payment: nil, DeliveryDate: nil, ValidUntil: nil,
			}},
			Comments: []manager.TenderFeedEntry{}, DecisionHistory: []manager.TenderDecision{}, Now: now,
		},
		found: true,
	}
	service, handler := testTenderHandler(t, reader, now)
	require.NotNil(t, service)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		httpServer.URL+"/api/v1/tenders?source=tektorg&source=click&score=5&score=none&sort=offer:desc&page=2&pageSize=50&pageToken=current-cursor",
		nil,
	)
	require.NoError(t, err)
	request.Header.Set("Origin", "https://softline.ksg.rocks")
	request.Header.Set("X-User-Name", url.QueryEscape("Иван Иванов"))
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "https://softline.ksg.rocks", response.Header.Get("Access-Control-Allow-Origin"))
	body := decodeJSON(t, response.Body)
	require.NotContains(t, body, "total")
	require.Equal(t, now.Format(time.RFC3339), body["now"])
	row := body["items"].([]any)[0].(map[string]any)
	require.Nil(t, row["decision"])
	require.Nil(t, row["score"])
	require.Nil(t, row["offerRub"])
	require.Equal(t, []any{}, body["sources"])
	require.Equal(t, "next-cursor", body["nextPageToken"])
	require.Equal(t, []string{"tektorg", "click"}, reader.query.Sources)
	require.Equal(t, []string{"5", "none"}, reader.query.Scores)
	require.Equal(t, manager.TenderSort{Key: "offer", Direction: "desc"}, reader.query.Sort)
	require.Equal(t, 2, reader.query.Page)
	require.Equal(t, 50, reader.query.PageSize)
	require.Equal(t, "current-cursor", reader.query.PageToken)
	require.Equal(t, "Иван Иванов", reader.userName)

	detailResponse, err := http.Get(httpServer.URL + "/api/v1/tenders/id-1")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, detailResponse.StatusCode)
	detail := decodeJSON(t, detailResponse.Body)
	require.Equal(t, "id-1", detail["id"])
	require.NotContains(t, detail, "tender")
	items := detail["items"].([]any)
	require.Len(t, items, 2)
	require.NotContains(t, items[0].(map[string]any), "catalogMatch")
	require.Equal(t, map[string]any{
		"sku": "SKU-1", "name": "Catalog license", "priceRub": 1234.5,
	}, items[1].(map[string]any)["catalogMatch"])
	require.Equal(t, []any{}, detail["comments"])
	proposal := detail["proposal"].(map[string]any)
	require.Nil(t, proposal["saved"])
	system := proposal["system"].(map[string]any)
	require.Nil(t, system["payment"])
	require.Nil(t, system["deliveryDate"])
	require.Nil(t, system["validUntil"])
}

func TestListTendersWireOmitsDeprecatedTotalAndDecodesLegacy(t *testing.T) {
	response, err := NewTenderServer(&tenderReader{}, nil, nil).ListTenders(
		t.Context(),
		&procurementv1.ListTendersRequest{},
	)
	require.NoError(t, err)
	wire, err := proto.Marshal(response)
	require.NoError(t, err)
	for len(wire) > 0 {
		number, kind, tagLength := protowire.ConsumeTag(wire)
		require.GreaterOrEqual(t, tagLength, 0)
		require.NotEqual(t, protowire.Number(2), number)
		valueLength := protowire.ConsumeFieldValue(number, kind, wire[tagLength:])
		require.GreaterOrEqual(t, valueLength, 0)
		wire = wire[tagLength+valueLength:]
	}

	legacyWire := protowire.AppendTag(nil, 2, protowire.VarintType)
	legacyWire = protowire.AppendVarint(legacyWire, 37)
	legacy := &procurementv1.ListTendersResponse{}
	require.NoError(t, proto.Unmarshal(legacyWire, legacy))
	require.Equal(t, int32(37), legacy.GetTotal()) //nolint:staticcheck // Verify deprecated wire compatibility.
}

func TestCountTendersUsesListFiltersAndReturnsZeroExplicitly(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := &tenderReader{}
	service, handler := testTenderHandler(t, reader, now)
	response, err := service.CountTenders(t.Context(), &procurementv1.CountTendersRequest{
		Q: "  лицензия ", Source: []string{"tektorg"}, Status: []string{"new"},
		Score: []string{"3"}, Vendor: []string{"kaspersky"}, DeadlineFrom: "2026-11-28",
		DeadlineTo: "2026-11-30", NmcMin: serverFloat64Ptr(10), NmcMax: serverFloat64Ptr(20), IncludeArchived: true,
	})
	require.NoError(t, err)
	require.Zero(t, response.GetTotal())
	require.Equal(t, manager.TenderReadQuery{
		Text: "лицензия", Sources: []string{"tektorg"}, Statuses: []string{"new"},
		Scores: []string{"3"}, Vendors: []string{"kaspersky"}, DeadlineFrom: serverStringPtr("2026-11-28"),
		DeadlineTo: serverStringPtr("2026-11-30"), NMCMin: serverFloat64Ptr(10), NMCMax: serverFloat64Ptr(20),
		IncludeArchived: true,
	}, reader.query)

	httpResult := httptest.NewRecorder()
	handler.ServeHTTP(httpResult, httptest.NewRequest(
		http.MethodGet, "/api/v1/tenders/count?source=tektorg", nil,
	))
	require.Equal(t, http.StatusOK, httpResult.Code, httpResult.Body.String())
	require.JSONEq(t, `{"total":0}`, httpResult.Body.String())
	invalid := httptest.NewRecorder()
	handler.ServeHTTP(invalid, httptest.NewRequest(
		http.MethodGet, "/api/v1/tenders/count?nmcMin=NaN", nil,
	))
	require.Equal(t, http.StatusBadRequest, invalid.Code, invalid.Body.String())
}

func serverStringPtr(value string) *string { return &value }

func serverFloat64Ptr(value float64) *float64 { return &value }

func TestTenderServerMapsOnlyInvalidPageTokenToInvalidArgument(t *testing.T) {
	service := NewTenderServer(
		&tenderReader{err: fmt.Errorf("decoding cursor: %w", storage.ErrInvalidPageToken)},
		nil,
		nil,
	)
	_, err := service.ListTenders(t.Context(), &procurementv1.ListTendersRequest{})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	service = NewTenderServer(&tenderReader{err: errors.New("database unavailable")}, nil, nil)
	_, err = service.ListTenders(t.Context(), &procurementv1.ListTendersRequest{})
	require.Equal(t, codes.Internal, status.Code(err))
}

func TestTenderServerOmitsEmptyNextPageToken(t *testing.T) {
	response, err := NewTenderServer(&tenderReader{}, nil, nil).ListTenders(
		t.Context(),
		&procurementv1.ListTendersRequest{},
	)
	require.NoError(t, err)
	require.Nil(t, response.NextPageToken)
}

func TestTenderHandlerSeparatesStubsUnknownRoutesAndCORS(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	_, handler := testTenderHandler(t, &tenderReader{}, now)
	preflight := httptest.NewRequest(http.MethodOptions, "/api/v1/tenders/id/status", nil)
	preflight.Header.Set("Origin", "https://softline.ksg.rocks")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodPost)
	preflight.Header.Set("Access-Control-Request-Headers", "Content-Type, X-User-Name")
	preflightResult := httptest.NewRecorder()
	handler.ServeHTTP(preflightResult, preflight)
	require.Equal(t, http.StatusNoContent, preflightResult.Code)
	require.Contains(t, preflightResult.Header().Get("Access-Control-Allow-Headers"), "X-User-Name")

	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/tenders/id/status"},
		{http.MethodPatch, "/api/v1/tenders/id/comments/comment"},
		{http.MethodDelete, "/api/v1/tenders/id/comments/comment"},
		{http.MethodPut, "/api/v1/tenders/id/proposal"},
		{http.MethodGet, "/api/v1/tenders/id/proposal"},
		{http.MethodPost, "/api/v1/tenders/id/proposal/render"},
		{http.MethodDelete, "/api/v1/tenders/id"},
		{http.MethodGet, "/api/v1/tenders/deadlines"},
		{http.MethodGet, "/api/v1/vendors"},
		{http.MethodGet, "/api/v1/me"},
		{http.MethodGet, "/api/v1/stats/vendors"},
		{http.MethodGet, "/api/v1/catalog/items"},
		{http.MethodGet, "/api/v1/catalog/items/SKU-1"},
		{http.MethodPut, "/api/v1/tenders/id/files/file"},
		{http.MethodPost, "/api/v1/tenders/id/decision"},
		{http.MethodGet, "/api/v1/tenders/id/transitions"},
		{http.MethodPost, "/api/v1/tenders/id/reanalyze"},
		{http.MethodPost, "/api/v1/tenders"},
	} {
		stub := httptest.NewRecorder()
		handler.ServeHTTP(stub, httptest.NewRequest(route.method, route.path, nil))
		require.Equal(t, http.StatusNotImplemented, stub.Code, route)
		require.Equal(t, "not_implemented", decodeJSONBytes(t, stub.Body.Bytes())["code"])
	}

	unknown := httptest.NewRecorder()
	handler.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/api/v1/unknown", nil))
	require.Equal(t, http.StatusNotFound, unknown.Code)
	require.Equal(t, "not_found", decodeJSONBytes(t, unknown.Body.Bytes())["code"])

	invalidUser := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
	invalidUser.Header.Set("X-User-Name", "%FF")
	invalidUserResult := httptest.NewRecorder()
	handler.ServeHTTP(invalidUserResult, invalidUser)
	require.Equal(t, http.StatusBadRequest, invalidUserResult.Code)
	require.Equal(t, "forbidden", grpcCode(codes.PermissionDenied))

	invalidAmount := httptest.NewRecorder()
	handler.ServeHTTP(
		invalidAmount,
		httptest.NewRequest(http.MethodGet, "/api/v1/tenders?nmcMin=NaN", nil),
	)
	require.Equal(t, http.StatusBadRequest, invalidAmount.Code)
	for _, path := range []string{"/api/v1/catalog/typo", "/api/v1/catalog/items/missing/x"} {
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusNotFound, result.Code, path)
	}
}

func TestTenderHandlerServesNativeGRPCOverSameH2CListener(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	summary := transportSummary(now)
	reader := &tenderReader{found: true, count: 23, detail: manager.TenderDetail{
		TenderSummary: summary, Items: []manager.TenderItem{}, Files: []manager.TenderFile{},
		Proposal: manager.TenderProposal{System: manager.TenderProposalDraft{Rows: []manager.TenderProposalRow{}}},
		Comments: []manager.TenderFeedEntry{}, DecisionHistory: []manager.TenderDecision{}, Now: now,
	}}
	service := NewTenderServer(reader, nil, func() time.Time { return now })
	grpcServer := grpc.NewServer()
	procurementv1.RegisterTenderAPIServer(grpcServer, service)
	handler, err := NewHandler(t.Context(), service, grpcServer, nil, "Менеджер")
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpServer := &http.Server{Handler: h2c.NewHandler(handler, &http2.Server{})}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Shutdown(context.Background()) })

	connection, err := grpc.NewClient(
		listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	client := procurementv1.NewTenderAPIClient(connection)
	response, err := client.Ping(t.Context(), &procurementv1.PingRequest{})
	require.NoError(t, err)
	require.Equal(t, now, response.GetNow().AsTime())
	grpcDetail, err := client.GetTender(t.Context(), &procurementv1.GetTenderRequest{Id: "id-1"})
	require.NoError(t, err)
	require.Equal(t, "id-1", grpcDetail.GetTender().GetId())
	grpcCount, err := client.CountTenders(t.Context(), &procurementv1.CountTendersRequest{Source: []string{"tektorg"}})
	require.NoError(t, err)
	require.Equal(t, int32(23), grpcCount.GetTotal())
	httpResponse, err := http.Get("http://" + listener.Addr().String() + "/api/v1/tenders/id-1")
	require.NoError(t, err)
	require.Equal(t, "id-1", decodeJSON(t, httpResponse.Body)["id"])
}

func TestTenderHandlerCarriesTenThousandRowsWithinClientTimeout(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	items := make([]manager.TenderSummary, 10_000)
	for i := range items {
		items[i] = transportSummary(now)
		items[i].ID = fmt.Sprintf("id-%05d", i)
	}
	reader := &tenderReader{list: manager.TenderReadResult{
		Items: items, UpdatedAt: now, Sources: []manager.TenderSourceStatus{}, Now: now,
	}}
	service := NewTenderServer(reader, nil, func() time.Time { return now })
	grpcServer := grpc.NewServer(grpc.MaxSendMsgSize(64 << 20))
	procurementv1.RegisterTenderAPIServer(grpcServer, service)
	handler, err := NewHandler(t.Context(), service, grpcServer, nil, "Менеджер")
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpServer := &http.Server{Handler: h2c.NewHandler(handler, &http2.Server{})}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Shutdown(context.Background()) })

	connection, err := grpc.NewClient(
		listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	requestCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	response, err := procurementv1.NewTenderAPIClient(connection).ListTenders(
		requestCtx,
		&procurementv1.ListTendersRequest{Page: 1, PageSize: 10_000},
	)
	require.NoError(t, err)
	require.Len(t, response.GetItems(), 10_000)
}

func testTenderHandler(t *testing.T, reader *tenderReader, now time.Time) (*TenderServer, http.Handler) {
	t.Helper()
	service := NewTenderServer(reader, nil, func() time.Time { return now })
	grpcServer := grpc.NewServer()
	procurementv1.RegisterTenderAPIServer(grpcServer, service)
	handler, err := NewHandler(
		t.Context(), service, grpcServer, []string{"https://softline.ksg.rocks"}, "Менеджер",
	)
	require.NoError(t, err)
	return service, handler
}

func transportSummary(now time.Time) manager.TenderSummary {
	return manager.TenderSummary{
		ID:          "id-1",
		Listings:    []manager.TenderListing{{Source: "tektorg", Number: "42", URL: "https://example.test"}},
		Title:       "Tender",
		Customer:    manager.TenderCustomer{Name: "Customer"},
		NMC:         manager.TenderNMC{AmountRub: nil, State: "absent", VAT: "unknown"},
		PublishedAt: now.Add(-time.Hour),
		DeadlineAt:  now.Add(time.Hour),
		Status:      "processing",
		Admission: manager.TenderAdmission{
			State:      "review",
			Reason:     "pending",
			Conditions: []manager.TenderAdmissionCondition{},
		},
		ScoreConditions: []manager.TenderScoreCondition{
			{Code: "prepayment", Verdict: "unknown"}, {Code: "by_invoice", Verdict: "unknown"},
			{Code: "no_attached_spec", Verdict: "unknown"}, {Code: "time_to_submit", Verdict: "unknown"},
			{Code: "time_to_deliver", Verdict: "unknown"},
		},
		ScoreExplanation: "pending",
		Payment:          manager.TenderPayment{Kind: "unknown", Days: nil},
		QuotePrep:        "not_started",
		Recommendation:   "check",
		Risks:            []string{},
		Vendors:          []string{},
		ContractFormat:   "unknown",
	}
}

func decodeJSON(t *testing.T, body io.ReadCloser) map[string]any {
	t.Helper()
	defer func() { require.NoError(t, body.Close()) }()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	return decodeJSONBytes(t, data)
}

func decodeJSONBytes(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var value map[string]any
	require.NoError(t, json.Unmarshal(data, &value), string(data))
	return value
}

func TestProposalDraftProtoCarriesTheManualCheckNote(t *testing.T) {
	note := "требуется ручная проверка"
	view := proposalDraftProto(manager.TenderProposalDraft{Rows: []manager.TenderProposalRow{
		{ID: "r1", SKU: "A", Name: "Checked", Qty: 1, PriceRub: 10, VATRate: 22},
		{
			ID:              "r2",
			SKU:             "B",
			Name:            "Needs a look",
			Qty:             1,
			PriceRub:        10,
			VATRate:         22,
			ManualCheck:     true,
			ManualCheckNote: &note,
		},
	}})
	require.False(t, view.GetRows()[0].GetManualCheck())
	require.Nil(t, view.GetRows()[0].ManualCheckNote)
	require.True(t, view.GetRows()[1].GetManualCheck())
	require.Equal(t, note, view.GetRows()[1].GetManualCheckNote())
}

func TestTenderResponseShowsTheManualCheckNoteToTheFrontend(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	summary := transportSummary(now)
	note := "Условия заказчика не проверены по каталогу, требуется ручная проверка: Рег.номер ПО: 205"
	reader := &tenderReader{
		detail: manager.TenderDetail{
			TenderSummary: summary, Items: []manager.TenderItem{}, Files: []manager.TenderFile{},
			Proposal: manager.TenderProposal{System: manager.TenderProposalDraft{Rows: []manager.TenderProposalRow{
				{ID: "r1", SKU: "A", Name: "Checked", Qty: 1, PriceRub: 10, VATRate: 22},
				{
					ID:              "r2",
					SKU:             "B",
					Name:            "Needs a look",
					Qty:             1,
					PriceRub:        10,
					VATRate:         22,
					ManualCheck:     true,
					ManualCheckNote: &note,
				},
			}}},
			Comments: []manager.TenderFeedEntry{}, DecisionHistory: []manager.TenderDecision{}, Now: now,
		},
		found: true,
	}
	_, handler := testTenderHandler(t, reader, now)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	response, err := http.Get(httpServer.URL + "/api/v1/tenders/id-1")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	rows := decodeJSON(t, response.Body)["proposal"].(map[string]any)["system"].(map[string]any)["rows"].([]any)
	require.Len(t, rows, 2)
	require.NotEqual(t, true, rows[0].(map[string]any)["manualCheck"], "a checked row carries no marker")
	require.NotContains(t, rows[0], "manualCheckNote")
	require.Equal(t, true, rows[1].(map[string]any)["manualCheck"])
	require.Equal(t, note, rows[1].(map[string]any)["manualCheckNote"])
}

func TestTenderProductStatusUsesSameListAndCountFilter(t *testing.T) {
	list, err := tenderReadQuery(&procurementv1.ListTendersRequest{HideUnmatchedProducts: true})
	require.NoError(t, err)
	count, err := tenderCountQuery(&procurementv1.CountTendersRequest{HideUnmatchedProducts: true})
	require.NoError(t, err)
	require.True(t, list.HideUnmatchedProducts)
	require.True(t, count.HideUnmatchedProducts)

	item := tenderProto(manager.TenderSummary{ProductState: entities.TenderProductsReview})
	require.Equal(t, "review", item.GetProductState())
	require.Nil(t, tenderProto(manager.TenderSummary{}).ProductState)
}
