package qualification

import (
	"math/big"
	"regexp"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type ModelRequest struct {
	Evidence EvidenceSet `json:"evidence"`
	Criteria []string    `json:"criteria"`
	LotID    string      `json:"lot_id"`
}

type ModelCitation struct {
	ID    string `json:"id"`
	Quote string `json:"quote"`
}

type ModelFinding struct {
	Code     string                        `json:"code"`
	Verdict  entities.QualificationVerdict `json:"verdict"`
	LotID    string                        `json:"lot_id"`
	Stage    string                        `json:"stage"`
	Value    string                        `json:"value"`
	Currency string                        `json:"currency"`
	Evidence []ModelCitation               `json:"evidence"`
}

type ModelUsage struct {
	PromptTokens     *int64   `json:"prompt_tokens"`
	CompletionTokens *int64   `json:"completion_tokens"`
	CachedTokens     *int64   `json:"-"`
	CacheWriteTokens *int64   `json:"-"`
	Cost             *float64 `json:"cost"`
	CacheDiscount    *float64 `json:"cache_discount"`
	GenerationID     string   `json:"-"`
	Provider         string   `json:"-"`
}

var nmcField = regexp.MustCompile(`(?:^|[[:space:][:punct:]])(?:нмцк?|начальная(?: \(максимальная\))? цена)[: \t–—-]*`)
var ruble = regexp.MustCompile(`(?:₽|руб|\brub\b|\brur\b)`)
var amountText = regexp.MustCompile(`[0-9][0-9 \x{00a0}\x{202f}]*(?:[.,][0-9]+)?`)

func ApplyFindings(
	facts entities.QualificationFacts, evidence EvidenceSet, findings []ModelFinding,
) entities.QualificationFacts {
	facts.EvidenceComplete = evidence.Complete
	for index, condition := range facts.Conditions {
		if condition.Verdict != entities.QualificationUnknown {
			continue
		}
		candidates := make([]ModelFinding, 0, 1)
		for _, finding := range findings {
			if finding.Code == condition.Code {
				candidates = append(candidates, finding)
			}
		}
		if len(candidates) != 1 || candidates[0].LotID != facts.LotID {
			continue
		}
		finding := candidates[0]
		proofs := verifiedCitations(finding, evidence)
		if len(proofs) == 0 {
			continue
		}
		if index == nmcIndex && evidence.Complete && finding.Verdict == entities.QualificationUnknown &&
			finding.Value == "absent" && anyProof(proofs, absentNMC) {
			facts.PriceAbsent = true
			facts.Conditions[index].Note = "В документах прямо указано отсутствие НМЦ."
			facts.Conditions[index].Evidence = proofs
			continue
		}
		if finding.Verdict != entities.QualificationYes && finding.Verdict != entities.QualificationNo {
			continue
		}
		if index == softwareIndex && facts.MixedSubject {
			continue
		}
		if finding.Verdict == entities.QualificationYes && !evidence.Complete &&
			(index == submissionIndex || index == smbIndex || index == softwareIndex) {
			continue
		}
		note := findingNote(index, finding, proofs)
		if note != "" {
			facts.Conditions[index] = entities.QualificationCheck{
				Code: condition.Code, Verdict: finding.Verdict, Note: note, Evidence: proofs,
			}
			if index == nmcIndex {
				facts.PriceAbsent = false
			}
		}
	}
	return facts
}

func verifiedCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	var result []entities.QualificationEvidence
	for _, citation := range finding.Evidence {
		quote := strings.Join(strings.Fields(citation.Quote), " ")
		if len(quote) < 12 || len(quote) > 700 {
			return nil
		}
		matched := false
		for _, fragment := range set.Fragments {
			if fragment.ID != citation.ID || (fragment.LotID != "" && fragment.LotID != finding.LotID) {
				continue
			}
			if !strings.Contains(strings.Join(strings.Fields(fragment.Text), " "), quote) {
				continue
			}
			result = append(result, entities.QualificationEvidence{
				Source: fragment.Source, Version: fragment.Version, LotID: fragment.LotID, Quote: quote,
			})
			matched = true
			break
		}
		if !matched {
			return nil
		}
	}
	return result
}

func findingNote(index int, f ModelFinding, proofs []entities.QualificationEvidence) string {
	switch index {
	case softwareIndex:
		if f.Verdict == entities.QualificationYes && anyProof(proofs, softwareSubject) {
			return "В источнике прямо указана закупка ПО или лицензии."
		}
	case nmcIndex:
		if CheckAmount(f.Value, f.Currency) == f.Verdict && anyProof(proofs, func(text string) bool {
			return nmcQuoteContains(text, f.Value)
		}) {
			return priceNote(f.Verdict, f.Value)
		}
	case submissionIndex:
		if f.Stage == "submission" {
			return submissionNote(f.Verdict, proofs)
		}
	case smbIndex:
		return smbNote(f.Verdict, proofs)
	}
	return ""
}

func nmcQuoteContains(text, value string) bool {
	location := nmcField.FindStringIndex(text)
	if location == nil {
		return false
	}
	tail := text[location[1]:]
	match := amountText.FindStringIndex(tail)
	if match == nil || match[0] != 0 || !ruble.MatchString(tail[match[1]:]) {
		return false
	}
	want, ok := new(big.Rat).SetString(cleanNumber(value))
	got, valid := new(big.Rat).SetString(cleanNumber(tail[:match[1]]))
	return ok && valid && want.Cmp(got) == 0
}

func cleanNumber(value string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(value), ""), ",", ".")
}

func absentNMC(text string) bool {
	return strings.Contains(text, "без нмц") || strings.Contains(text, "нмц не указана") ||
		strings.Contains(text, "нмц не указано") || strings.Contains(text, "нмц не установлена")
}

func anyProof(proofs []entities.QualificationEvidence, predicate func(string) bool) bool {
	for _, proof := range proofs {
		if predicate(normalized(proof.Quote)) {
			return true
		}
	}
	return false
}

func submissionNote(verdict entities.QualificationVerdict, proofs []entities.QualificationEvidence) string {
	extra := anyProof(proofs, func(text string) bool {
		return strings.Contains(text, "должен быть приложен к заявке") ||
			strings.Contains(text, "в составе заявки необходимо") ||
			strings.Contains(text, "обеспечение заявки требуется")
	})
	if verdict == entities.QualificationNo && extra {
		return "В требованиях к подаче указаны дополнительные документы или обеспечение заявки."
	}
	if verdict == entities.QualificationYes && !extra && anyProof(proofs, func(text string) bool {
		return strings.Contains(text, "для участия достаточно коммерческого предложения") ||
			strings.Contains(text, "при подаче требуется только коммерческое предложение")
	}) {
		return "Документ подтверждает, что для подачи достаточно КП."
	}
	return ""
}

func smbNote(verdict entities.QualificationVerdict, proofs []entities.QualificationEvidence) string {
	only := anyProof(proofs, func(text string) bool {
		return strings.Contains(text, "только для субъектов мсп") ||
			strings.Contains(text, "только для субъектов малого")
	})
	open := anyProof(proofs, func(text string) bool {
		return strings.Contains(text, "участие открыто для всех поставщиков") ||
			strings.Contains(text, "ограничение по мсп не установлено")
	})
	if only && !open && verdict == entities.QualificationNo {
		return "Документ ограничивает участие субъектами МСП."
	}
	if open && !only && verdict == entities.QualificationYes {
		return "Документ подтверждает отсутствие ограничения по МСП."
	}
	return ""
}
