package matching

import (
	"regexp"
	"strconv"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

var readInteger = regexp.MustCompile(`[0-9]+`)

// CommercialFacts converts saved matching requirements into the facts used by every read surface.
func CommercialFacts(values []Fact) entities.ProcurementReadFacts {
	facts := entities.ProcurementReadFacts{PaymentKind: unknownVerdict, ContractFormat: unknownVerdict}
	for _, fact := range values {
		value := strings.TrimSpace(fact.Value)
		normalized := strings.ToLower(strings.ReplaceAll(value, "ё", "е"))
		switch fact.Field {
		case "payment":
			facts.PaymentTerms = readString(value)
			switch {
			case strings.Contains(normalized, "предоплат"):
				facts.PaymentKind = "prepay"
			case strings.Contains(normalized, "постоплат"), strings.Contains(normalized, "после оплат"):
				facts.PaymentKind = "postpay"
			case strings.Contains(normalized, "част") && strings.Contains(normalized, "оплат"):
				facts.PaymentKind = "mixed"
			}
			facts.PaymentDays = readPositiveInt(normalized)
		case "delivery":
			facts.RequiredDeliveryDays = readPositiveInt(normalized)
		case "quote_validity":
			facts.OfferValidityDays = readPositiveInt(normalized)
		}
	}
	return facts
}

// QuoteVATUnconfirmed reports whether a saved catalog quote lacks a confirmed VAT-inclusive price.
func QuoteVATUnconfirmed(quote *Quote) bool {
	if quote == nil {
		return false
	}
	for _, component := range quote.Components {
		if component.HasVAT == nil || !*component.HasVAT {
			return true
		}
	}
	return false
}

func readPositiveInt(value string) *int {
	raw := readInteger.FindString(value)
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		return nil
	}
	return &parsed
}

func readString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
