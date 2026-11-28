package qualification

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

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
	Reason   string                        `json:"reason"`
	Stage    string                        `json:"stage"`
	Value    string                        `json:"value"`
	Currency string                        `json:"currency"`
	Evidence []ModelCitation               `json:"evidence"`

	// Origin and Mixed are set by the subject-first classifier only and never come from JSON.
	// A finding from OriginSubjectFirst is made from the short lot text: its quote is checked
	// as a significant part of a name line of the lot instead of a label or regexp.
	Origin FindingOrigin `json:"-"`
	Mixed  bool          `json:"-"`

	displayedSubject []EvidenceFragment
}

// FindingOrigin tells which path produced a finding. The zero value is the common model.
type FindingOrigin string

const OriginSubjectFirst FindingOrigin = "subject_first"

func (f ModelFinding) subjectFirst() bool {
	return f.Origin == OriginSubjectFirst && f.Code == entities.QualificationSoftware
}

type ModelUsage struct {
	PromptTokens     *int64   `json:"prompt_tokens"`
	CompletionTokens *int64   `json:"completion_tokens"`
	CachedTokens     *int64   `json:"-"`
	CacheWriteTokens *int64   `json:"-"`
	Cost             *float64 `json:"cost"`
	CacheDiscount    *float64 `json:"cache_discount"`
	// CostEstimate is a price-list estimate from token counts (subject path only), not the provider's bill.
	CostEstimate *float64 `json:"-"`
	GenerationID string   `json:"-"`
	Model        string   `json:"-"`
	Provider     string   `json:"-"`
}

const submissionStage = "submission"

var namedLot = regexp.MustCompile(`(?i)(?:лот[а-я]*\s+(?:№\s*)?[0-9]|лот[а-я]*\s*№)`)

func ApplyFindings(
	facts entities.QualificationFacts, evidence EvidenceSet, findings []ModelFinding,
) entities.QualificationFacts {

	facts.EvidenceComplete = evidence.Complete
	checkDocumentRules(&facts, evidence, findings)
	checkPublishedRuleConflicts(&facts, evidence)
	checkRoseltorgProcedureSubjectConflict(&facts, evidence)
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

func applyFinding(facts *entities.QualificationFacts, evidence EvidenceSet, index int, finding ModelFinding) {
	applyCheckedFinding(facts, evidence, index, finding)
	if index != softwareIndex || !finding.subjectFirst() {
		return
	}
	// The verdict may come from a general procedure title: re-run the lot document checks
	// that the loop in the manager would skip after a confirmed refusal.
	checkRoseltorgProcedureSubjectConflict(facts, evidence)
	GuardCanarySubjectNo(&facts.Conditions[index], evidence, facts.LotID, false)
	if check := &facts.Conditions[index]; check.Verdict == entities.QualificationUnknown {
		check.Note += subjectFirstCohortNote
	}
}

// holdNoForUnreadDocuments keeps a "no" made from the short lot text from excluding a procurement
// whose documents are unavailable or only partly read: the specification may name software.
func holdNoForUnreadDocuments(check *entities.QualificationCheck, evidence EvidenceSet, lotID string) {
	if check.Verdict != entities.QualificationNo || !incompleteDocumentsFor(evidence, lotID) {
		return
	}
	check.Verdict = entities.QualificationUnknown
	check.ReasonCode = entities.QualificationIncompleteSource
	check.Note += " Документы лота недоступны или прочитаны не полностью, ответ требует проверки."
}

func incompleteDocumentsFor(evidence EvidenceSet, lotID string) bool {
	if lotID == "" {
		return len(evidence.incompleteDocumentLots) > 0
	}
	return slices.Contains(evidence.incompleteDocumentLots, lotID) ||
		slices.Contains(evidence.incompleteDocumentLots, "")
}

func applyCheckedFinding(
	facts *entities.QualificationFacts, evidence EvidenceSet, index int, finding ModelFinding,
) {

	if finding.Verdict != entities.QualificationYes && finding.Verdict != entities.QualificationNo {
		return
	}
	check := &facts.Conditions[index]
	if index == nmcIndex || finding.LotID != facts.LotID || (index == softwareIndex && facts.MixedSubject) {
		markUnverifiedFinding(check)
		return
	}
	if index == softwareIndex && finding.Verdict == entities.QualificationNo &&
		incompleteProcedureSubject(*check, evidence, facts.LotID) {

		return
	}
	proofs := verifiedCitations(finding, evidence)
	if len(proofs) == 0 || contradictingEvidence(index, finding, evidence) {
		markUnverifiedFinding(check)
		return
	}
	note := findingNote(index, finding, proofs)
	if note == "" {
		markUnverifiedFinding(check)
		return
	}
	*check = entities.QualificationCheck{
		Code: check.Code, Verdict: finding.Verdict, Note: note, Evidence: proofs,
	}
}

func markUnverifiedFinding(check *entities.QualificationCheck) {
	if check.ReasonCode == "" || check.ReasonCode == entities.QualificationMissingEvidence {
		check.ReasonCode = entities.QualificationUnverifiedFinding
		check.Note += " Основание ответа модели не прошло проверку."
	}
}

func verifiedCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	if finding.subjectFirst() {
		return subjectFirstCitations(finding, set)
	}
	return quotedCitations(finding, set)
}

func quotedCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	var result []entities.QualificationEvidence
	subjectRequired := finding.Code == entities.QualificationSoftware && finding.Verdict == entities.QualificationNo
	for _, citation := range finding.Evidence {
		quote := canonicalCitation(citation.Quote)
		if size := utf8.RuneCountInString(quote); size < 8 || size > 700 {
			continue
		}
		for _, fragment := range set.Fragments {
			if !citableFragment(fragment, citation.ID, finding) {
				continue
			}
			for _, line := range fragment.intactLines() {
				if quoteNegated(canonicalCitation(line), quote) ||
					(subjectRequired && !isSubjectCitation(fragment, line, quote)) {

					continue
				}
				result = append(result, entities.QualificationEvidence{
					Source: fragment.Source, Version: fragment.Version, LotID: fragment.LotID,
					FileID: fragment.FileID, Quote: strings.TrimSpace(line),
				})
				break
			}
			break
		}
	}
	return result
}

func citableFragment(fragment EvidenceFragment, id string, finding ModelFinding) bool {
	return fragment.ID == id && applicableFragment(fragment, finding.LotID) &&
		(!finding.subjectFirst() || !fragment.document)
}

func canonicalCitation(text string) string {
	text = strings.Map(func(r rune) rune {
		switch r {
		case '–', '—':
			return '-'
		case '«', '»', '“', '”', '"':
			return -1
		default:
			return r
		}
	}, normalized(text))
	return strings.TrimRight(strings.Join(strings.Fields(text), " "), ".;")
}

func isSubjectCitation(fragment EvidenceFragment, line, quote string) bool {
	if fragment.procedureSubject {
		return canonicalCitation(line) == quote
	}
	if fragment.Source == roseltorgProcedureSubjectSource {
		return false
	}
	subject, label := labeledSubject(normalized(line))
	if fragment.Source != cardTitleSource && (subject == "" || label == genericNameLabel) {
		return false
	}
	if subject == "" {
		subject = line
	}
	if nonSoftwareSubject(subject) {
		return true
	}
	if placeholderSubject(subject) || len(strings.Fields(subject)) < 2 {
		return false
	}
	return canonicalCitation(line) == quote || canonicalCitation(subject) == quote
}

func applicableFragment(fragment EvidenceFragment, lotID string) bool {
	if fragment.ambiguousLot {
		return false
	}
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

func contradictingEvidence(index int, finding ModelFinding, set EvidenceSet) bool {
	for _, fragment := range set.Fragments {
		if !applicableFragment(fragment, finding.LotID) {
			continue
		}
		proof := []entities.QualificationEvidence{{Quote: fragment.Text}}
		switch index {
		case softwareIndex:
			if finding.Verdict == entities.QualificationNo && hasSoftwareClues(fragment.Text) {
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
		if f.subjectFirst() {
			return subjectFirstNote(f.Verdict)
		}
		if f.Verdict == entities.QualificationYes && anyProof(proofs, softwareSubject) {
			return "В источнике прямо указана закупка ПО или лицензии."
		}
		if f.Verdict == entities.QualificationNo {
			return "В источнике указан предмет закупки вне категории ПО."
		}
	case submissionIndex:
		if f.Stage == submissionStage {
			return submissionNote(f.Verdict, proofs)
		}
	case smbIndex:
		return smbNote(f.Verdict, proofs)
	}
	return ""
}

const (
	// subjectFirstCohortNote marks every unaccepted subject-first outcome so that cascade results
	// can be told from common-path ones by note (historical name: "cohort" dates from the canary).
	subjectFirstCohortNote = " Предмет проверен моделью по названию и позициям."
	// subjectFirstFallbackNote marks a lot rechecked by the common model with documents.
	subjectFirstFallbackNote = " Предмет перепроверен по документам после короткого вызова."
	subjectFirstYesNote      = "Модель определила предмет как ПО по названию и позициям."
	subjectFirstNoNote       = "Модель определила предмет вне категории ПО по названию и позициям."
)

func subjectFirstNote(verdict entities.QualificationVerdict) string {
	if verdict == entities.QualificationYes {
		return subjectFirstYesNote
	}
	if verdict == entities.QualificationNo {
		return subjectFirstNoNote
	}
	return ""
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
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if requiresAdditionalDocument(line) || asserted(line, "обеспечение заявки требуется") ||
				competitiveProcedure(line) {

				return true
			}
		}
		return false
	})
	if verdict == entities.QualificationNo && extra {
		return "В требованиях к подаче указаны дополнительные документы или обеспечение заявки."
	}
	if verdict == entities.QualificationYes && !extra && anyProof(proofs, sufficientOffer) {
		return "Документ подтверждает, что для подачи достаточно КП."
	}
	return ""
}

func sufficientOffer(text string) bool {
	return asserted(text, "для участия достаточно коммерческого предложения") ||
		asserted(text, "при подаче требуется только коммерческое предложение")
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
