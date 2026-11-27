package qualification

import (
	"regexp"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const roseltorgProcedureSubjectSource = "card.procedure_subject"

var roseltorgProcedureSubject = regexp.MustCompile(
	`(?i)^(?:номер процедуры\s*:?\s+\S+\s+)?наименование процедуры\s*:?\s+(.+?)` +
		`(?:\s+описание процедуры(?:\s|:|$)|\s+торговая секция(?:\s|:|$)|$)`,
)

var roseltorgRegionalLot = regexp.MustCompile(
	`^(?:юг|сзфо|сибирь и дв|москва-центр|урал-по(?:ложье|волжье))[.]\s+[а-я][а-я0-9 -]*$`,
)

var roseltorgAddressLot = regexp.MustCompile(
	`^(?:(?:ул[.]|б-р|бул[.]|пр-т|пер[.])\s+)?[а-я][а-я -]*(?:,\s*|\s+)(?:д[.]\s*)?[0-9]+[а-я]?` +
		`(?:,?\s*корп(?:ус)?[.]?\s*[0-9]+[а-я]?)?(?:\s+\(копия\))?$`,
)

var physicalLotWork = regexp.MustCompile(`^(?:подготовка и обследовани|диагностик|ремонт|монтаж|восстановлени)`)

func cardSubject(card entities.ProcurementCard) (string, string) {
	if card.Key.Source != "roseltorg" || len(card.Lots) != 1 || card.Lots[0].ID == "" {
		return card.Title, cardTitleSource
	}
	lot := card.Lots[0]
	if !roseltorgLocationTitle(card.Title, lot.Items) ||
		(strings.TrimSpace(lot.Subject) != "" && !roseltorgLocationTitle(lot.Subject, lot.Items)) ||
		slices.ContainsFunc(lot.Items, lotItemHasSoftware) {

		return card.Title, cardTitleSource
	}
	info, _ := property(card.Properties, "информация о процедуре")
	if match := roseltorgProcedureSubject.FindStringSubmatch(
		strings.Join(strings.Fields(info), " "),
	); len(
		match,
	) == 2 &&
		!namedLot.MatchString(match[1]) {

		return match[1], roseltorgProcedureSubjectSource
	}
	return card.Title, cardTitleSource
}

func roseltorgLocationTitle(title string, items []entities.ProcurementItem) bool {
	title = strings.Join(strings.Fields(normalized(title)), " ")
	if hasSoftwareClues(title) || nonSoftwareSubject(title) {
		return false
	}
	if placeholderSubject(title) || roseltorgRegionalLot.MatchString(title) {
		return true
	}
	if !roseltorgAddressLot.MatchString(title) {
		return false
	}

	// A name followed by a number can be a product model. Require independent address or work evidence.
	return strings.Contains(title, "корп") || strings.HasPrefix(title, "б-р ") ||
		strings.HasPrefix(title, "ул. ") || slices.ContainsFunc(items, func(item entities.ProcurementItem) bool {
		return physicalLotWork.MatchString(normalized(item.Name))
	})
}

func isDuplicateLocationItem(item entities.ProcurementItem, title, field string) bool {
	return field == roseltorgProcedureSubjectSource && item.OKPD2 == "" &&
		strings.TrimSpace(item.Description) == "" && normalized(item.Name) == normalized(title)
}

func lotItemHasSoftware(item entities.ProcurementItem) bool {
	return strings.HasPrefix(item.OKPD2, "58.29.") || hasSoftwareClues(item.Name) || hasSoftwareClues(item.Description)
}

func subjectCheckFromTitle(
	card entities.ProcurementCard, verdict entities.QualificationVerdict, note, field, title string,
) entities.QualificationCheck {

	result := check(entities.QualificationSoftware, verdict, note, field, title)
	if field == roseltorgProcedureSubjectSource {
		result.Evidence[0].LotID = card.Lots[0].ID
	}
	return result
}

func hasProcedureSubject(check entities.QualificationCheck) bool {
	return slices.ContainsFunc(check.Evidence, func(proof entities.QualificationEvidence) bool {
		return proof.Source == roseltorgProcedureSubjectSource
	})
}

func incompleteProcedureSubject(check entities.QualificationCheck, evidence EvidenceSet, lotID string) bool {
	return lotID != "" && hasProcedureSubject(check) && slices.Contains(evidence.incompleteDocumentLots, lotID)
}

func checkRoseltorgProcedureSubjectConflict(facts *entities.QualificationFacts, evidence EvidenceSet) {
	check := &facts.Conditions[softwareIndex]
	if check.Verdict == entities.QualificationUnknown || !hasProcedureSubject(*check) {
		return
	}

	for _, fragment := range evidence.Fragments {
		if !fragment.document || fragment.LotID == "" || !applicableFragment(fragment, facts.LotID) {
			continue
		}
		for _, line := range fragment.intactLines() {
			if !contradictsProcedureSubject(check.Verdict, line) {
				continue
			}
			markEvidenceConflict(check, "Предмет в документе лота расходится с названием общей процедуры.",
				entities.QualificationEvidence{
					Source: fragment.Source, Version: fragment.Version, LotID: fragment.LotID,
					FileID: fragment.FileID, Quote: strings.TrimSpace(line),
				})
			return
		}
	}

	if check.Verdict == entities.QualificationNo && incompleteProcedureSubject(*check, evidence, facts.LotID) {
		check.Verdict = entities.QualificationUnknown
		check.ReasonCode = entities.QualificationIncompleteSource
		check.Note = "Предмет общей процедуры вне категории ПО. Содержание документа лота требует проверки."
	}
}

func contradictsProcedureSubject(verdict entities.QualificationVerdict, line string) bool {
	subject, label := labeledSubject(normalized(line))
	explicit := subject != "" && label != genericNameLabel
	if verdict == entities.QualificationNo {
		return softwareSubject(line) || (explicit && hasSoftwareClues(subject))
	}
	return explicit && nonSoftwareSubject(subject)
}
