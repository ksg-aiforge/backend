package roseltorg

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRoseltorgProcedureAndLot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div id="auction_search_results" class="js-etp-procedure-grid">
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
			href="/procedure/B2611261053117/1">First lot</a>
			<div class="search-results__status status__icon--acceptance">Прием заявок 6 дн.</div>
			<div><p class="search-results__inline-title">Окончание приема заявок</p>
			<time class="search-results__time">02.12.2026 в 16:00</time></div></div>
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
				href="/procedure/B2611261053117/2">Second lot</a></div>
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
			href="/procedure/B2611261053117/3">Third lot</a>
			<div class="search-results__status status__icon--finished">Процедура завершена</div></div>
		</div><nav class="pagination"><button class="pagination__link--active" data-href="?page=0">1</button>
			<button class="pagination__link" data-href="?page=0">1</button></nav>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 3)
	require.Equal(t, "B2611261053117", page.Observations[0].Number)
	require.Equal(t, "B2611261053117/1", page.Observations[0].Key.ExternalID)
	require.Equal(t, entities.ProcurementStatusOpen, page.Observations[0].Status)
	require.Equal(t, "Прием заявок", page.Observations[0].OriginalStatus)
	require.Nil(t, page.Observations[0].PublishedAt)
	require.NotNil(t, page.Observations[0].Deadline)
	require.Equal(t, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC), *page.Observations[0].Deadline)
	require.Equal(t, "B2611261053117/2", page.Observations[1].Key.ExternalID)
	require.Equal(t, entities.ProcurementStatusUnknown, page.Observations[1].Status)
	require.Equal(t, entities.ProcurementStatusClosed, page.Observations[2].Status)
}

func TestCardRecognizesOpenForSubmissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1 class="lot-expand-text__text">Test lot</h1>
			<div class="lot-statuses"><div class="lot-status lot-status--acceptance">
				Прием заявок 6 дн.</div></div>
			<div class="lot-start-registration lot-card-info">
				<div class="lot-card-info__value">до 02.12.26 16:00 (МСК)</div></div>
			<div class="lot-units__list"><div class="lot-unit__no-price">НМЦ не указано</div></div>
			<div class="lot-item__sum lot-price no-price"><span>НМЦ</span> не указано</div>
			<div class="lot-type-name lot-card-info">
				<div class="lot-card-info__title">Способ проведения</div>
				<div class="lot-card-info__value">Процедура по закупке с выбором победителя</div>
			</div>
			<div class="lot-item__request lot-card-info">
				<p class="lot-card-info__title">Обеспечение заявки</p>
				<span class="lot-item__summ">Не предусмотрено</span>
			</div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "B2511261007149/2"},
		Summary: entities.ProcurementSummary{Status: entities.ProcurementStatusUnknown},
	})
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementStatusOpen, card.Record.Status)
	require.Equal(t, "Прием заявок", card.Record.OriginalStatus)
	require.NotNil(t, card.Record.Deadline)
	require.Equal(t, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC), *card.Record.Deadline)
	require.Equal(t, "не указано", card.Record.Properties["НМЦ"])
	require.Equal(t, "Процедура по закупке с выбором победителя", card.Record.Properties["Способ проведения"])
	require.Equal(t, "Не предусмотрено", card.Record.Properties["Обеспечение заявки"])
}

func TestCardReadsLotPositionsAndPublicDocuments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1 class="lot-expand-text__text">Test lot</h1>
			<div class="lot-units__list">
				<div class="lot-units__item">
					<div class="lot-unit__name">Предоставление права на использование программного обеспечения сканер уязвимостей</div>
					<div class="lot-unit__quantity">1984</div>
					<div class="lot-unit__okei">шт</div>
				</div>
			</div>
			<nav><a href="/imuschestvo/akcii-i-cennye-bumagi/prava-polzovaniya-i-litsenzii">Права пользования и лицензии</a></nav>
			<a href="/documents/navigation.pdf">Navigation PDF</a>
			<div class="lot-docs" id="documents"><a class="lot-docs__file file-docx"
				href="https://com.roseltorg.ru/file/get/t/LotDocuments/id/4615651/name/requirements.docx">Requirements</a>
				<a class="lot-docs__file file-docx"
				href="https://com.roseltorg.ru/file/get/t/LotDocuments/id/4615652/name/requirements.docx">Requirements copy</a></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "COM25112600125/1"},
	})
	require.NoError(t, err)
	require.Equal(t, []entities.ProcurementItem{{
		Name:     "Предоставление права на использование программного обеспечения сканер уязвимостей",
		Quantity: ptr("1984"), Unit: "шт",
	}}, card.Record.Lots[0].Items)
	require.Equal(t, []entities.ProcurementFile{
		{
			ID: "4615651", LotID: "1", Name: "Requirements",
			URL: "https://com.roseltorg.ru/file/get/t/LotDocuments/id/4615651/name/requirements.docx",
		},
		{
			ID: "4615652", LotID: "1", Name: "Requirements copy",
			URL: "https://com.roseltorg.ru/file/get/t/LotDocuments/id/4615652/name/requirements.docx",
		},
	}, card.Record.Files)
}

func TestCardReadsOnlyRequestedLotPositions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1 class="lot-expand-text__text">Server procurement</h1>
			<div id="lot-units-list-wrapper-1" class="lot-units__list">
				<div class="lot-units__item"><div class="lot-unit__name">Сервер Supermicro GPU 4U Server 422GB-NR</div>
					<div class="lot-unit__quantity">1</div><div class="lot-unit__okei">Штука</div></div>
			</div>
			<div id="lot-units-list-wrapper-2" class="lot-units__list">
				<div class="lot-units__item"><div class="lot-unit__name">Related lot</div></div>
			</div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "B2611261912256/1"},
	})
	require.NoError(t, err)
	require.Equal(t, []entities.ProcurementItem{{
		Name: "Сервер Supermicro GPU 4U Server 422GB-NR", Quantity: ptr("1"), Unit: "Штука",
	}}, card.Record.Lots[0].Items)
}

func ptr(value string) *string {
	return &value
}

func TestFilteredListReadsPublicationDateFromLot(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /procedures/search", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		if values.Get("status[]") != "0" || values.Get("start_date_published") != "26.10.26" ||
			values.Get("end_date_published") != "26.11.26" || values.Get("sort") != "date_published_down" {

			http.Error(w, "invalid registry filters", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`<div class="js-etp-procedure-grid">
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
			href="/procedure/B2511261007149/2">Test lot</a>
			<div class="search-results__status status__icon--acceptance">Прием заявок</div></div>
			</div><nav class="pagination"><button class="pagination__link--active" data-href="?page=0">1</button></nav>`))
	})
	handler.HandleFunc("GET /procedure/B2511261007149/2", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1 class="lot-expand-text__text">Test lot</h1>
			<div class="lot-common-info__row"><div class="lot-common-info__text">Публикация извещения</div>
			<div class="lot-common-info__value">25.11.26 10:07 (МСК)</div></div>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{
		PublishedSince: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC),
		To:             time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.True(t, page.End)
	require.Len(t, page.Observations, 1)
	publication := page.Observations[0].PublishedAt
	require.NotNil(t, publication)
	require.Equal(t, time.Date(2026, 11, 25, 7, 7, 0, 0, time.UTC), *publication)
}

func TestTruncatedListCannotCompletePoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(
				`<div class="js-etp-procedure-grid"><div class="js-etp-procedure-grid-item"><a class="search-results__link--description" href="/procedure/B1/1">Test</a></div></div>`,
			),
		)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	result, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.Error(t, err)
	require.False(t, result.End)
}

func TestCancelledLotOverridesAnOpenListing(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	summary := entities.ProcurementSummary{Status: entities.ProcurementStatusOpen, Deadline: &deadline}
	root, err := source.ParseHTML([]byte(`<div class="lot-status">Отменен</div>`))
	require.NoError(t, err)

	setLotStatus(&summary, source.FirstClass(root, "lot-status"), "lot-status--acceptance")

	require.Equal(t, entities.ProcurementStatusClosed, summary.Status)
	require.Equal(t, "Отменен", summary.OriginalStatus)
}
