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
	Model            string   `json:"-"`
	Provider         string   `json:"-"`
}

var nmcAmount = regexp.MustCompile(
	`(?:^|[[:space:][:punct:]])(?:нмцк?|начальная(?: \(максимальная\))? цена)[: \t–—-]*` +
		`([0-9][0-9 \x{00a0}\x{202f}]*(?:[.,][0-9]+)?)[ ]*(?:₽|руб|\brub\b|\brur\b)`,
)
var namedLot = regexp.MustCompile(`(?i)(?:лот[а-я]*\s+(?:№\s*)?[0-9]|лот[а-я]*\s*№)`)

func ApplyFindings(
	facts entities.QualificationFacts, evidence EvidenceSet, findings []ModelFinding,
) entities.QualificationFacts {

	facts.EvidenceComplete = evidence.Complete
	checkUnpublishedNMC(&facts, evidence)
	byCode := make(map[string][]ModelFinding, len(findings))
	for _, finding := range findings {
		byCode[finding.Code] = append(byCode[finding.Code], finding)
	}
	for index, condition := range facts.Conditions {
		candidates := byCode[condition.Code]
		if condition.Verdict == entities.QualificationUnknown && !condition.Conflict && len(candidates) == 1 {
			applyFinding(&facts, evidence, index, candidates[0])
		}
	}
	return facts
}

func checkUnpublishedNMC(facts *entities.QualificationFacts, set EvidenceSet) {
	if !facts.PriceAbsent {
		return
	}
	for _, fragment := range set.Fragments {
		if !applicableFragment(fragment, facts.LotID) {
			continue
		}
		text := normalized(fragment.Text)
		if amount := nmcAmount.FindString(text); amount != "" {
			check := &facts.Conditions[nmcIndex]
			check.Conflict = true
			check.Note = "Опубликованные сведения о НМЦ расходятся."
			check.Evidence = append(check.Evidence, entities.QualificationEvidence{
				Source:  fragment.Source,
				Version: fragment.Version,
				LotID:   fragment.LotID,
				Quote:   strings.TrimSpace(amount),
			})
			facts.PriceAbsent = false
			return
		}
	}
}

func applyFinding(facts *entities.QualificationFacts, evidence EvidenceSet, index int, finding ModelFinding) {
	if finding.LotID != facts.LotID || (index == softwareIndex && facts.MixedSubject) {
		return
	}
	proofs := verifiedCitations(finding, evidence)
	if len(proofs) == 0 || contradictingEvidence(index, finding, evidence) {
		return
	}
	if index == nmcIndex && evidence.Complete && finding.Verdict == entities.QualificationUnknown &&
		finding.Value == "absent" && anyProof(proofs, absentNMC) && !hasPublishedNMC(evidence, facts.LotID) {

		facts.PriceAbsent = true
		facts.Conditions[index].Note = "В документах прямо указано отсутствие НМЦ."
		facts.Conditions[index].Evidence = proofs
		return
	}
	if finding.Verdict != entities.QualificationYes && finding.Verdict != entities.QualificationNo {
		return
	}
	if finding.Verdict == entities.QualificationYes && !evidence.Complete {
		return
	}
	note := findingNote(index, finding, proofs)
	if note == "" {
		return
	}
	facts.Conditions[index] = entities.QualificationCheck{
		Code: facts.Conditions[index].Code, Verdict: finding.Verdict, Note: note, Evidence: proofs,
	}
	if index == nmcIndex {
		facts.PriceAbsent = false
	}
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
			if fragment.ID != citation.ID || !applicableFragment(fragment, finding.LotID) {
				continue
			}
			position := strings.Index(strings.Join(strings.Fields(fragment.Text), " "), quote)
			if position < 0 || quoteNegated(fragment.Text, quote) {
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

func applicableFragment(fragment EvidenceFragment, lotID string) bool {
	if fragment.LotID != "" {
		return fragment.LotID == lotID
	}
	return !namedLot.MatchString(fragment.Text)
}

func quoteNegated(text, quote string) bool {
	text = normalized(strings.Join(strings.Fields(text), " "))
	quote = normalized(quote)
	before, after, found := strings.Cut(text, quote)
	if !found {
		return true
	}
	if strings.HasSuffix(before, "не ") {
		return true
	}
	suffix := strings.TrimLeft(after, " :–—-")
	return strings.HasPrefix(suffix, "нет") || strings.HasPrefix(suffix, "не ")
}

func asserted(text, phrase string) bool {
	return strings.Contains(text, phrase) && !quoteNegated(text, phrase)
}

func hasPublishedNMC(set EvidenceSet, lotID string) bool {
	for _, fragment := range set.Fragments {
		if applicableFragment(fragment, lotID) && nmcAmount.MatchString(normalized(fragment.Text)) {
			return true
		}
	}
	return false
}

func contradictingEvidence(index int, finding ModelFinding, set EvidenceSet) bool {
	for _, fragment := range set.Fragments {
		if !applicableFragment(fragment, finding.LotID) {
			continue
		}
		proof := []entities.QualificationEvidence{{Quote: fragment.Text}}
		switch index {
		case nmcIndex:
			if finding.Value != "" && finding.Value != "absent" && conflictsWithAmount(fragment.Text, finding.Value) {
				return true
			}
		case submissionIndex:
			if finding.Verdict == entities.QualificationYes && submissionNote(entities.QualificationNo, proof) != "" {
				return true
			}
		case smbIndex:
			if smbEvidenceConflicts(finding.Verdict, normalized(fragment.Text)) {
				return true
			}
		}
	}
	return false
}

func smbEvidenceConflicts(verdict entities.QualificationVerdict, text string) bool {
	return (verdict == entities.QualificationYes && smbOnly(text)) ||
		(verdict == entities.QualificationNo && smbOpen(text))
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
	match := nmcAmount.FindStringSubmatch(text)
	if len(match) != 2 || !asserted(text, strings.TrimSpace(match[0])) {
		return false
	}
	return equalAmount(value, match[1])
}

func conflictsWithAmount(text, value string) bool {
	text = normalized(text)
	if absentNMC(text) {
		return true
	}
	for _, match := range nmcAmount.FindAllStringSubmatch(text, -1) {
		if !equalAmount(value, match[1]) {
			return true
		}
	}
	return false
}

func equalAmount(x, y string) bool {
	a, ok := new(big.Rat).SetString(cleanNumber(x))
	b, valid := new(big.Rat).SetString(cleanNumber(y))
	return ok && valid && a.Cmp(b) == 0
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
		return asserted(text, "должен быть приложен к заявке") ||
			asserted(text, "в составе заявки необходимо") ||
			asserted(text, "обеспечение заявки требуется")
	})
	if verdict == entities.QualificationNo && extra {
		return "В требованиях к подаче указаны дополнительные документы или обеспечение заявки."
	}
	if verdict == entities.QualificationYes && !extra && anyProof(proofs, func(text string) bool {
		return asserted(text, "для участия достаточно коммерческого предложения") ||
			asserted(text, "при подаче требуется только коммерческое предложение")
	}) {

		return "Документ подтверждает, что для подачи достаточно КП."
	}
	return ""
}

func smbNote(verdict entities.QualificationVerdict, proofs []entities.QualificationEvidence) string {
	only, open := anyProof(proofs, smbOnly), anyProof(proofs, smbOpen)
	if only && !open && verdict == entities.QualificationNo {
		return "Документ ограничивает участие субъектами МСП."
	}
	if open && !only && verdict == entities.QualificationYes {
		return "Документ подтверждает отсутствие ограничения по МСП."
	}
	return ""
}

func smbOnly(text string) bool {
	return asserted(text, "только для субъектов мсп") || asserted(text, "только для субъектов малого")
}

func smbOpen(text string) bool {
	return asserted(text, "участие открыто для всех поставщиков") ||
		asserted(text, "ограничение по мсп не установлено")
}
