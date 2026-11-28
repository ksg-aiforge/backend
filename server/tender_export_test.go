package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"git.limits.run/ksg/ai_forge/backend/entities"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
)

const exportTestPath = "/api/v1/tenders/export.xlsx"

func (r *tenderReader) ExportRows(
	ctx context.Context,
	_ time.Time,
	query manager.TenderReadQuery,
) ([]manager.TenderExportRow, error) {

	r.query = query
	r.userName = UserName(ctx)
	return r.exportRows, r.err
}

func TestTenderExportHTTP(t *testing.T) {
	now := time.Date(2026, 11, 27, 21, 2, 0, 0, time.UTC)
	score, amount, offer := 0, 1_234_567.895, 92_100.0
	reader := &tenderReader{exportRows: []manager.TenderExportRow{{
		Score:    &score,
		Number:   "0007",
		Title:    "Ноутбуки",
		Vendors:  []string{"kaspersky", "other"},
		Customer: "=1+2",
		Source:   "sber",
		Deadline: now,
		NMC:      manager.TenderNMC{AmountRub: &amount, State: "unverified"},
		OfferRub: &offer,
		Status:   "quote_ready",
	}}}
	query := url.Values{
		"q":               {"  ноутбуки +  "},
		"source":          {"sber", "rts"},
		"status":          {"new", "processing"},
		"vendor":          {"kaspersky", "other"},
		"score":           {"0", "none"},
		"includeArchived": {"true"},
		"sort":            {"vendor:desc"},
		"deadlineFrom":    {"2026-11-27"},
		"deadlineTo":      {"2026-11-29"},
		"nmcMin": {
			"0",
		},
		"nmcMax":  {"1600000"},
		"columns": {"score,title,vendors,customer,source,deadline,nmc,offer,status"},
	}
	_, handler := testTenderHandler(t, reader, now)
	request := httptest.NewRequest(http.MethodGet, exportTestPath+"?"+query.Encode(), nil)
	request.Header.Set("Origin", "https://softline.ksg.rocks")
	request.Header.Set("X-User-Name", url.QueryEscape("Тест Менеджер"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "https://softline.ksg.rocks", response.Header().Get("Access-Control-Allow-Origin"))
	require.Contains(t, response.Header().Get("Access-Control-Expose-Headers"), "Content-Disposition")
	require.Equal(t, "attachment; filename=zayavki-2026-11-28.xlsx", response.Header().Get("Content-Disposition"))
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.Equal(
		t, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", response.Header().Get("Content-Type"),
	)
	require.Equal(t, "Тест Менеджер", reader.userName)
	require.Equal(t, "ноутбуки +", reader.query.Text)
	require.Equal(t, query["source"], reader.query.Sources)
	require.Equal(t, query["status"], reader.query.Statuses)
	require.Equal(t, query["vendor"], reader.query.Vendors)
	require.Equal(t, query["score"], reader.query.Scores)
	require.Equal(t, query.Get("deadlineFrom"), *reader.query.DeadlineFrom)
	require.Equal(t, query.Get("deadlineTo"), *reader.query.DeadlineTo)
	require.InDelta(t, 0, *reader.query.NMCMin, 0)
	require.InDelta(t, 1_600_000, *reader.query.NMCMax, 0)
	require.True(t, reader.query.IncludeArchived)
	require.Equal(t, manager.TenderSort{Key: "vendor", Direction: "desc"}, reader.query.Sort)

	book := openTenderWorkbook(t, response.Body.Bytes())
	rows, err := book.GetRows("Заявки")
	require.NoError(t, err)
	require.Equal(t, [][]string{
		{"Балл", "Номер и название", "Вендор", "Заказчик", "Площадка", "Срок подачи", "НМЦ", "ЦКП", "Статус"},
		{"0", "0007 Ноутбуки", "Kaspersky, Другой", "=1+2", "Сбербанк", "28.11.2026 00:02",
			"1 234 567,9 ₽ (не подтверждена)", "92 100 ₽", "КП готово"},
	}, rows)
	formula, err := book.GetCellFormula("Заявки", "D2")
	require.NoError(t, err)
	require.Empty(t, formula)
}

func TestTenderExportHTTPRejectsInvalidQuery(t *testing.T) {
	for _, query := range []string{
		"sort=vendors:asc", "source=unknown", "nmcMin=-1", "columns=", "columns=score,score",
		"columns=title&columns=score", "page=1", "pageSize=0", "page_size=2", "pageToken=", "page_token=x",
		"q=%z",
	} {
		t.Run(query, func(t *testing.T) {
			_, handler := testTenderHandler(t, &tenderReader{}, time.Time{})
			request := httptest.NewRequest(http.MethodGet, exportTestPath+"?"+query, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, http.StatusBadRequest, response.Code)
			require.Contains(t, response.Body.String(), "invalid_argument")
			require.Empty(t, response.Header().Get("Content-Disposition"))
		})
	}
}

func TestTenderExportHTTPEmptyAndFailed(t *testing.T) {
	reader := &tenderReader{}
	_, handler := testTenderHandler(t, reader, time.Time{})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, exportTestPath, nil))
	require.Equal(t, http.StatusOK, response.Code)
	book := openTenderWorkbook(t, response.Body.Bytes())
	rows, err := book.GetRows("Заявки")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Len(t, rows[0], 9)

	reader.err = errors.New("store error")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, exportTestPath, nil))
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.JSONEq(t, `{"code":"internal","message":"internal server error"}`, response.Body.String())
	require.Empty(t, response.Header().Get("Content-Disposition"))
}

func openTenderWorkbook(t *testing.T, data []byte) *excelize.File {
	t.Helper()
	book, err := excelize.OpenReader(bytes.NewReader(data))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, book.Close()) })
	return book
}

func TestTenderWorkbookRollsOverAndPreservesEmptyValues(t *testing.T) {
	now := time.Date(2026, 11, 28, 7, 20, 0, 0, time.UTC)
	rows := []manager.TenderExportRow{
		{Number: "01", Title: "А", Customer: "+7", Deadline: now, Source: "click", Status: "new"},
		{Number: "02", Title: "Б", Customer: "-2", Deadline: now, Source: "rts", Status: "processing"},
		{Number: "03", Title: "В", Customer: "@buyer", Deadline: now, Source: "mosreg", Status: "excluded"},
	}
	data, err := tenderWorkbookWithSheetLimit(t.Context(), rows, 2, false)
	require.NoError(t, err)
	book := openTenderWorkbook(t, data)
	require.Equal(t, []string{"Заявки", "Заявки 2"}, book.GetSheetList())
	first, err := book.GetRows("Заявки")
	require.NoError(t, err)
	second, err := book.GetRows("Заявки 2")
	require.NoError(t, err)
	require.Len(t, first, 3)
	require.Len(t, second, 2)
	require.Equal(t, first[0], second[0])
	require.Equal(
		t,
		[]string{"—", "03 В", "", "@buyer", "Мосрег", "28.11.2026 10:20", "нет НМЦ", "", "Исключена"},
		second[1],
	)
	for _, cell := range []string{"D2", "D3"} {
		formula, formulaErr := book.GetCellFormula("Заявки", cell)
		require.NoError(t, formulaErr)
		require.Empty(t, formula)
	}
}

func TestTenderExportHTTPReturnsMoreThanTheOldLimit(t *testing.T) {
	now := time.Date(2026, 11, 28, 7, 20, 0, 0, time.UTC)
	rows := make([]manager.TenderExportRow, 10_001)
	for i := range rows {
		rows[i] = manager.TenderExportRow{
			Number: strconv.Itoa(i + 1), Title: "Закупка", Deadline: now, Source: "tektorg", Status: "new",
		}
	}
	_, handler := testTenderHandler(t, &tenderReader{exportRows: rows}, now)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, exportTestPath, nil))
	require.Equal(t, http.StatusOK, response.Code)
	book := openTenderWorkbook(t, response.Body.Bytes())
	cells, err := book.GetRows("Заявки")
	require.NoError(t, err)
	require.Len(t, cells, 10_002)
	require.Equal(t, "10001 Закупка", cells[10_001][1])
}

func TestTenderWorkbookRoundsRublesLikeTheList(t *testing.T) {
	near, half, carry := 1.0049, 1.005, 1.999
	rows := []manager.TenderExportRow{
		{NMC: manager.TenderNMC{AmountRub: &near}},
		{NMC: manager.TenderNMC{AmountRub: &half}},
		{NMC: manager.TenderNMC{AmountRub: &carry}},
	}
	data, err := tenderWorkbook(t.Context(), rows, false)
	require.NoError(t, err)
	book := openTenderWorkbook(t, data)
	for i, expected := range []string{"1 ₽", "1,01 ₽", "2 ₽"} {
		actual, cellErr := book.GetCellValue("Заявки", "G"+strconv.Itoa(i+2))
		require.NoError(t, cellErr)
		require.Equal(t, expected, actual)
	}
}

func TestTenderExportIncludesProductsOnRequest(t *testing.T) {
	reader := &tenderReader{exportRows: []manager.TenderExportRow{{
		Status:       "new",
		ProductState: entities.TenderProductsNotFound,
	}}}
	_, handler := testTenderHandler(t, reader, time.Now())
	query := url.Values{
		"columns":               {tenderExportColumns + ",products"},
		"hideUnmatchedProducts": {"true"},
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, exportTestPath+"?"+query.Encode(), nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.True(t, reader.query.HideUnmatchedProducts)
	book := openTenderWorkbook(t, response.Body.Bytes())
	header, err := book.GetCellValue("Заявки", "J1")
	require.NoError(t, err)
	require.Equal(t, "Товары", header)
	state, err := book.GetCellValue("Заявки", "J2")
	require.NoError(t, err)
	require.Equal(t, "Не найдены", state)
}
