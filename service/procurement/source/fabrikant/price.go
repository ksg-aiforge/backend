package fabrikant

import (
	"math/big"
	"regexp"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	ruble    = "RUB"
	usDollar = "USD"
)

// A single amount, followed by an optional currency and the registry's known qualifiers.
var pricePattern = regexp.MustCompile(
	`(?i)^(?:цена(?: *:)? )?((?:[0-9]+|[0-9]{1,3}(?: [0-9]{3})+)(?:[.,][0-9]{1,2})?)` +
		` *(₽|руб\.?|рублей|рубля|российский рубль|[A-Z]{3}|\$|€)?` +
		`(?: +(?:\((?:в т\.ч\. )?ндс *[0-9]+(?:[.,][0-9]+)?%\)|ндс *[0-9]+(?:[.,][0-9]+)?%))?` +
		`(?: +за [0-9]+ шт\.?)?$`,
)
var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func readPrice(text string) (string, string, bool) {
	match := pricePattern.FindStringSubmatch(strings.Join(strings.Fields(text), " "))
	if match == nil {
		return "", "", false
	}
	value := strings.ReplaceAll(strings.ReplaceAll(match[1], " ", ""), ",", ".")
	amount, ok := new(big.Rat).SetString(value)
	if !ok || amount.Sign() <= 0 {
		return "", "", false
	}
	return value, normalizedCurrency(match[2]), true
}

// The summary has no currency field, so only an explicitly ruble-denominated
// registry amount can be used as the fallback for a card.
func parsePrice(text string) *string {
	value, currency, ok := readPrice(text)
	if !ok || currency != ruble {
		return nil
	}
	return &value
}

func normalizedCurrency(label string) string {
	text := strings.ToUpper(strings.Join(strings.Fields(label), " "))
	switch text {
	case "₽", "РУБ", "РУБ.", "РУБЛЯ", "РУБЛЕЙ", "РОССИЙСКИЙ РУБЛЬ", "RUR":
		return ruble
	case "$", "ДОЛЛАР США":
		return usDollar
	case "€", "ЕВРО":
		return "EUR"
	case "КИТАЙСКИЙ ЮАНЬ":
		return "CNY"
	default:
		if currencyCode.MatchString(text) {
			return text
		}
		return ""
	}
}

func applyCardPrice(record *entities.ProcurementCard, text, label string) {
	currency := normalizedCurrency(label)
	if text == "" {
		if label != "" {
			if currency != record.Currency {
				record.Price, record.InitialPrice = nil, nil
			}
			record.Currency = currency
		}
		return
	}

	// An explicit but ambiguous card amount supersedes the list fallback.
	record.Price, record.InitialPrice, record.Currency = nil, nil, currency
	value, inline, ok := readPrice(text)
	if !ok || (label != "" && currency == "") ||
		(currency != "" && inline != "" && currency != inline) {

		record.Currency = ""
		return
	}
	if currency == "" {
		currency = inline
	}
	if currency != "" {
		record.Price, record.InitialPrice, record.Currency = &value, &value, currency
	}
}
