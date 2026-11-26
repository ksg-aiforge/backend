package qualification

import (
	"regexp"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const nmcLabel = `(?:нмцк?|начальная(?: \(максимальная\))? цена)`
const nmcMoney = `[: \t–—]+([0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*(?:[.,][0-9]{1,2})?)` +
	`[ \t\x{00a0}\x{202f}]*(?:₽|рублей|руб\.?|rub|rur)`

var publishedNMC = regexp.MustCompile(
	`^` + nmcLabel + nmcMoney + `[.;]?$`,
)

// Inline prices need an exact citation, except when they contradict another source.
var inlineNMC = regexp.MustCompile(
	`(?:^|[[:space:];])` + nmcLabel + nmcMoney + `(?:[,. ]+включая ндс)?[.;]?$`,
)
var possibleNMC = regexp.MustCompile(
	`(?:^|[[:space:];])` + nmcLabel + nmcMoney + `(?:$|[[:space:].,;])`,
)
var unpublishedNMC = regexp.MustCompile(
	`^(?:(?:` + nmcLabel + `[: \t–—]+)?без нмцк?|` + nmcLabel +
		`[: \t–—]+не (?:указана|указано|установлена))(?:$|[.;](?:[ \t]|$))`,
)
var submissionRequirement = regexp.MustCompile(
	`^(?:в составе заявки необходимо (?:представить|приложить|предоставить)|заявка должна содержать)(?:[ :]+(.*))?$`,
)
var additionalDocument = regexp.MustCompile(
	`(?:^|, | и )(?:копию )?(?:лицензию|декларацию|справку|выписку|сертификат|доверенность)(?:[ .,;]|$)`,
)

func checkDocumentRules(facts *entities.QualificationFacts, set EvidenceSet, findings []ModelFinding) {
	var priceCitations []entities.QualificationEvidence
	for _, finding := range findings {
		if finding.Code == entities.QualificationNMC && finding.LotID == facts.LotID {
			priceCitations = verifiedCitations(finding, set)
			break
		}
	}
	var nmc documentNMC
	var extra *entities.QualificationEvidence
	for _, fragment := range set.Fragments {
		if !applicableFragment(fragment, facts.LotID) {
			continue
		}
		lines := fragment.intactLines()
		for i, line := range lines {
			text := normalized(line)
			proof := entities.QualificationEvidence{
				Source:  fragment.Source,
				Version: fragment.Version,
				LotID:   fragment.LotID,
				Quote:   strings.TrimSpace(line),
			}
			nmc.observe(text, proof, priceCitations)
			if extra == nil {
				if quote := additionalDocumentQuote(lines[i:], text); quote != "" {
					proof.Quote = quote
					extra = &proof
				}
			}
		}
	}
	nmc.apply(facts, set.Complete)
	applyAdditionalDocument(&facts.Conditions[submissionIndex], extra)
}

func applyAdditionalDocument(submission *entities.QualificationCheck, extra *entities.QualificationEvidence) {
	if extra == nil || submission.Conflict || submission.Verdict == entities.QualificationNo {
		return
	}
	if submission.Verdict == entities.QualificationYes {
		submission.Verdict, submission.Conflict = entities.QualificationUnknown, true
		submission.Note = "Карточка и приложение расходятся в требованиях к составу заявки."
		submission.Evidence = append(slices.Clone(submission.Evidence), *extra)
		return
	}
	submission.Verdict = entities.QualificationNo
	submission.Note = "Документ требует приложить дополнительные документы при подаче заявки."
	submission.Evidence = []entities.QualificationEvidence{*extra}
}

func (fragment EvidenceFragment) intactLines() []string {
	lines := strings.Split(fragment.Text, "\n")
	if len(lines) > 0 && fragment.endsMidLine {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 0 && fragment.startsMidLine {
		lines = lines[1:]
	}
	return lines
}

type documentNMC struct {
	value         string
	published     *entities.QualificationEvidence
	unpublished   *entities.QualificationEvidence
	conflicting   *entities.QualificationEvidence
	possible      *entities.QualificationEvidence
	possibleValue string
}

func (n *documentNMC) observe(
	text string, proof entities.QualificationEvidence, citations []entities.QualificationEvidence,
) {

	if unpublishedNMC.MatchString(text) {
		n.unpublished = &proof
	}
	match := publishedNMC.FindStringSubmatch(text)
	if len(match) == 0 {
		inline := inlineNMC.FindStringSubmatchIndex(text)
		if len(inline) != 0 && isCitedNMC(text, inline, proof, citations) {
			match = []string{text[inline[0]:inline[1]], text[inline[2]:inline[3]]}
		}
	}
	if len(match) == 0 || CheckAmount(match[1], "RUB") == entities.QualificationUnknown {
		if possible := possibleNMC.FindStringSubmatch(text); len(possible) != 0 {
			if n.possible != nil && !equalAmount(n.possibleValue, possible[1]) {
				n.possibleValue = ""
			} else if n.possible == nil {
				n.possibleValue = possible[1]
			}
			n.possible = &proof
		}
		return
	}
	if n.published == nil {
		n.value, n.published = match[1], &proof
	} else if !equalAmount(n.value, match[1]) {
		n.conflicting = &proof
	}
}

func isCitedNMC(
	text string, match []int, proof entities.QualificationEvidence, citations []entities.QualificationEvidence,
) bool {

	prefix := strings.TrimSpace(text[:match[0]])
	if prefix != "" && prefix != "согласно извещению," && !strings.HasSuffix(prefix, "указана") {
		return false
	}
	if strings.Contains(prefix, " не ") || strings.Contains(prefix, "если") || strings.Contains(prefix, "ранее") {
		return false
	}
	clause := strings.TrimRight(strings.TrimSpace(text[match[0]:match[1]]), ".;")
	for _, citation := range citations {
		if citation.Source == proof.Source && citation.Version == proof.Version && citation.LotID == proof.LotID &&
			strings.Contains(normalized(citation.Quote), clause) {

			return true
		}
	}
	return false
}

func (n *documentNMC) apply(facts *entities.QualificationFacts, complete bool) {
	check := &facts.Conditions[nmcIndex]
	if check.Conflict {
		return
	}
	if n.published != nil && n.unpublished != nil {
		n.conflicting = n.unpublished
	}
	if n.conflicting != nil {
		unsetConflictingNMC(facts, *n.published, *n.conflicting)
		return
	}
	if n.possible != nil {
		n.applyPossiblePrice(facts, check)
		return
	}
	if n.published != nil && facts.PriceAbsent {
		unsetConflictingNMC(facts, *n.published)
		return
	}
	if check.Verdict != entities.QualificationUnknown {
		if n.unpublished != nil {
			unsetConflictingNMC(facts, *n.unpublished)
		} else if n.published != nil && !matchesKnownNMC(*check, n.value) {
			unsetConflictingNMC(facts, *n.published)
		}
		return
	}
	switch {
	case n.published != nil:
		verdict := CheckAmount(n.value, "RUB")
		if complete || verdict == entities.QualificationNo {
			check.Verdict, check.Note = verdict, priceNote(verdict, n.value)
			check.Evidence = []entities.QualificationEvidence{*n.published}
		}
	case n.unpublished != nil && complete:
		facts.PriceAbsent = true
		check.Note = "В документах прямо указано отсутствие НМЦ."
		check.Evidence = []entities.QualificationEvidence{*n.unpublished}
	}
}

func (n *documentNMC) applyPossiblePrice(
	facts *entities.QualificationFacts, check *entities.QualificationCheck,
) {

	switch {
	case n.unpublished != nil || facts.PriceAbsent:
		unsetConflictingNMC(facts, *n.possible)
	case check.Verdict != entities.QualificationUnknown && !matchesKnownNMC(*check, n.possibleValue):
		unsetConflictingNMC(facts, *n.possible)
	case n.published != nil && !equalAmount(n.value, n.possibleValue):
		unsetConflictingNMC(facts, *n.published, *n.possible)
	case check.Verdict == entities.QualificationYes:
		check.Verdict = entities.QualificationUnknown
		check.Note = "НМЦ требует проверки по полному условию в документе."
	}
}

func matchesKnownNMC(check entities.QualificationCheck, value string) bool {
	for _, proof := range check.Evidence {
		if equalAmount(proof.Quote, value) {
			return true
		}
		match := inlineNMC.FindStringSubmatch(normalized(proof.Quote))
		if len(match) != 0 && equalAmount(match[1], value) {
			return true
		}
	}
	return false
}

func unsetConflictingNMC(facts *entities.QualificationFacts, proofs ...entities.QualificationEvidence) {
	check := &facts.Conditions[nmcIndex]
	check.Verdict, check.Conflict = entities.QualificationUnknown, true
	check.Note = "Опубликованные сведения о НМЦ расходятся."
	check.Evidence = append(slices.Clone(check.Evidence), proofs...)
	facts.PriceAbsent = false
}

func submissionListHeading(text string) bool {
	match := submissionRequirement.FindStringSubmatch(text)
	return len(match) != 0 && strings.HasSuffix(text, ":") &&
		(match[1] == "" || match[1] == "следующие документы:")
}

func additionalDocumentQuote(lines []string, text string) string {
	if requiresAdditionalDocument(text) {
		return strings.TrimSpace(lines[0])
	}
	if !submissionListHeading(text) {
		return ""
	}
	for i, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		entry, bullet := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if !bullet {
			break
		}
		if requiresAdditionalDocument("заявка должна содержать " + normalized(entry)) {
			return strings.Join(lines[:i+2], "\n")
		}
	}
	return ""
}

func requiresAdditionalDocument(text string) bool {
	match := submissionRequirement.FindStringSubmatch(text)
	if len(match) == 0 || strings.ContainsAny(match[1], "();?") {
		return false
	}
	for _, qualifier := range []string{" если ", " при наличии", " при необходимости",
		" при поставке", " при исполнении", " при заключении", " по запросу", " по желанию", " не требуется", " необязательно"} {
		if strings.Contains(" "+match[1], qualifier) {
			return false
		}
	}
	alternatives := strings.Split(strings.ReplaceAll(match[1], " либо ", " или "), " или ")
	for _, option := range alternatives {
		if !additionalDocument.MatchString(option) {
			return false
		}
	}
	return true
}
