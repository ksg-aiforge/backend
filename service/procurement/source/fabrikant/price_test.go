package fabrikant

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestPriceRejectsUnconfirmedAmounts(t *testing.T) {
	for _, value := range []string{
		"-1 500 руб.",
		"−1 500 руб.",
		"от 900 000 до 1 200 000 руб.",
		"900 000 — 1 200 000 руб.",
		"Цена не указана, НДС 20%",
		"1 50 руб.",
	} {
		t.Run(value, func(t *testing.T) {
			require.Nil(t, parsePrice(value))
		})
	}
}

func TestCardPriceCurrencyIsVerified(t *testing.T) {
	for _, tc := range []struct {
		name, price, currency string
		wantAmount, wantCode  string
		fallback              bool
	}{
		{name: "rub_vat", price: "1 500 руб. НДС 20%", wantAmount: "1500", wantCode: ruble},
		{name: "usd_from_price", price: "12 000 USD", wantAmount: "12000", wantCode: usDollar},
		{name: "usd_from_field", price: "12 000", currency: "Доллар США", wantAmount: "12000", wantCode: usDollar},
		{name: "conflict", price: "12 000 USD", currency: "Российский рубль", fallback: true},
		{name: "unknown_currency", price: "12 000"},
		{name: "rub_fallback", fallback: true, wantAmount: "700", wantCode: ruble},
		{name: "foreign_field_with_rub_fallback", currency: "Доллар США", fallback: true, wantCode: usDollar},
		{name: "invalid_card_price_with_fallback", price: "-750 руб.", fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := entities.ProcurementCard{}
			if tc.fallback {
				amount := "700"
				card.InitialPrice, card.Currency = &amount, ruble
			}
			applyMainFields(&card, map[string]string{fieldPrice: tc.price, fieldCurrency: tc.currency})
			if tc.wantAmount == "" {
				require.Nil(t, card.InitialPrice)
			} else {
				require.NotNil(t, card.InitialPrice)
				require.Equal(t, tc.wantAmount, *card.InitialPrice)
			}
			if tc.wantCode != "" {
				require.Equal(t, tc.wantCode, card.Currency)
			}
		})
	}
}

func TestCardReconcilesPriceFromRegistry(t *testing.T) {
	for _, tc := range []struct {
		name, markup, amount, currency string
	}{
		{name: "fallback", amount: "58410.18", currency: ruble},
		{name: "foreign_currency_only", markup: priceField(fieldCurrency, "Доллар США"), currency: usDollar},
		{name: "conflict", markup: priceField(fieldCurrency, "Российский рубль") + priceField(fieldPrice, "12 000 USD")},
		{
			name: "new_amount", markup: priceField(fieldCurrency, "Российский рубль") + priceField(fieldPrice, "402 983.33"),
			amount: "402983.33", currency: ruble,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/44/catalog/procedure" {
					_, _ = fmt.Fprint(w, `<div class="mte-grid"><table><tr>
						<td class="row-publication_datetime">26.11.2026 23:19:57<span class="tz">(MSK+00:00)</span></td>
						<td><a href="/44/procedure/zmo/1">Test procurement</a></td>
						<td class="row-contract_start_price">58 410.18 RUB</td>
						</tr></table><span class="input-group-addon">Всего: 1</span>
						<ul class="pagination"><li class="active">1</li><li class="disabled">→</li></ul></div>`)
					return
				}
				_, _ = fmt.Fprint(w, "<h1>Test procurement</h1>", tc.markup)
			}))
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			connector := New(server.Client(), endpoint)

			page, err := connector.List(t.Context(), source.ListQuery{})
			require.NoError(t, err)
			require.Len(t, page.Observations, 1)
			summary := page.Observations[0]
			require.NotNil(t, summary.InitialPrice)
			require.Equal(t, "58410.18", *summary.InitialPrice)
			card, err := connector.Card(
				t.Context(),
				source.CardQuery{Key: summary.Key, URL: summary.URL, Summary: summary},
			)
			require.NoError(t, err)
			require.Equal(t, tc.currency, card.Record.Currency)
			if tc.amount == "" {
				require.Nil(t, card.Record.Price)
				require.Nil(t, card.Record.InitialPrice)
			} else {
				require.NotNil(t, card.Record.InitialPrice)
				require.Equal(t, tc.amount, *card.Record.InitialPrice)
			}
		})
	}
}

func priceField(label, value string) string {
	return fmt.Sprintf(`<div data-slot="field-root"><label data-slot="field-label">%s</label><div>%s</div></div>`,
		label, value)
}
