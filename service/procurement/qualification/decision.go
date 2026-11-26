package qualification

import (
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func Decide(facts entities.QualificationFacts) entities.QualificationAdmission {
	result := entities.QualificationAdmission{
		LotID: facts.LotID, Conditions: facts.Conditions[:],
		State: entities.QualificationReview, Selection: entities.QualificationNone,
		EvaluationState: entities.QualificationEvaluationCurrent,
	}
	if facts.Status == entities.ProcurementStatusClosed {
		result.State = entities.QualificationExcluded
		result.Reason = "Приём предложений закрыт."
		return result
	}

	if facts.StatusConflict {
		result.Reason = "Статус приёма и срок подачи расходятся."
		return result
	}

	var unresolved, confirmed []string
	for _, condition := range facts.Conditions {
		switch condition.Verdict {
		case entities.QualificationNo:
			result.State, result.Reason = entities.QualificationExcluded, condition.Note
			return result
		case entities.QualificationYes:
			confirmed = append(confirmed, condition.Note)
		case entities.QualificationUnknown:
			unresolved = append(unresolved, condition.Note)
		}
	}

	if facts.Status != entities.ProcurementStatusOpen {
		result.Reason = "Открытый приём предложений не подтверждён."
		return result
	}

	switch {
	case len(confirmed) == len(facts.Conditions):
		result.State, result.Selection = entities.QualificationAdmitted, entities.QualificationFull
		result.Reason = strings.Join(confirmed, " ")
	case len(confirmed) == len(facts.Conditions)-1 && facts.PriceAbsent && facts.EvidenceComplete &&
		facts.Conditions[nmcIndex].Verdict == entities.QualificationUnknown:
		result.Selection = entities.QualificationPreliminary
		result.Reason = "Заказчик не указал НМЦ. Предварительный подбор разрешён, КП ждёт подтверждения НМЦ."
	default:
		result.Reason = strings.TrimSpace(strings.Join(unresolved, " "))
		if result.Reason == "" {
			result.Reason = "Данных для допуска недостаточно."
		}
	}
	return result
}

// CompleteAdmission restores the matrix for historical rows written with missing checks.
func CompleteAdmission(admission entities.QualificationAdmission) entities.QualificationAdmission {
	byCode := make(map[string]entities.QualificationCheck, len(admission.Conditions))
	for _, check := range admission.Conditions {
		if _, duplicate := byCode[check.Code]; duplicate {
			byCode[check.Code] = unknownLegacyCheck(check.Code)
		} else {
			byCode[check.Code] = check
		}
	}

	codes := [...]string{
		entities.QualificationSoftware,
		entities.QualificationNMC,
		entities.QualificationSubmission,
		entities.QualificationSMB,
	}
	admission.Conditions = make([]entities.QualificationCheck, 0, len(codes))
	confirmed := 0
	for _, code := range codes {
		result := readStoredCheck(code, byCode[code])
		if result.Verdict == entities.QualificationYes {
			confirmed++
		}
		admission.Conditions = append(admission.Conditions, result)
	}

	preliminaryValid := confirmed == len(codes)-1 && recordedPriceAbsence(admission.Conditions[nmcIndex])
	if (admission.State == entities.QualificationAdmitted || admission.Selection == entities.QualificationFull) &&
		confirmed != len(codes) || admission.Selection == entities.QualificationPreliminary && !preliminaryValid {

		admission.State, admission.Selection = entities.QualificationReview, entities.QualificationNone
		admission.Reason = "В сохранённой версии отсутствуют подтверждения для допуска."
	}
	return admission
}

const (
	unpublishedCardPriceNote     = "Площадка прямо указывает, что НМЦ отсутствует."
	unpublishedDocumentPriceNote = "В документах прямо указано отсутствие НМЦ."
)

func recordedPriceAbsence(check entities.QualificationCheck) bool {
	if check.Verdict != entities.QualificationUnknown {
		return false
	}
	legacy := (check.ReasonCode == "" || check.ReasonCode == entities.QualificationLegacyReason) &&
		(check.Note == unpublishedCardPriceNote || check.Note == unpublishedDocumentPriceNote)
	if check.ReasonCode != entities.QualificationPriceAbsent && !legacy {
		return false
	}
	for _, proof := range check.Evidence {
		if proof.Source != "" && unpublishedNMC.MatchString(normalized(proof.Quote)) {
			return true
		}
		field := normalized(proof.Source)
		if (field == "нмц" || field == "начальная (максимальная) цена") &&
			unpublishedNMC.MatchString(field+" "+normalized(proof.Quote)) {

			return true
		}
	}
	return false
}

func readStoredCheck(code string, check entities.QualificationCheck) entities.QualificationCheck {
	switch check.Verdict {
	case entities.QualificationYes, entities.QualificationNo, entities.QualificationUnknown:
	default:
		return unknownLegacyCheck(code)
	}
	if check.Note == "" {
		check.Note = unknownLegacyCheck(code).Note
		if check.ReasonCode == "" {
			check.ReasonCode = entities.QualificationLegacyReason
		}
	}
	return check
}

func unknownLegacyCheck(code string) entities.QualificationCheck {
	return entities.QualificationCheck{
		Code: code, Verdict: entities.QualificationUnknown, ReasonCode: entities.QualificationLegacyReason,
		Note: "Причина отсутствует в сохранённой версии.",
	}
}
