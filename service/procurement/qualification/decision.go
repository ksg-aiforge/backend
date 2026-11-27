package qualification

import (
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func Decide(facts entities.QualificationFacts) entities.QualificationAdmission {
	result := entities.QualificationAdmission{
		LotID: facts.LotID, Conditions: facts.Conditions[:],
		State: entities.QualificationAdmitted, Selection: entities.QualificationFull,
		EvaluationState: entities.QualificationEvaluationCurrent,
	}
	if facts.Status == entities.ProcurementStatusClosed {
		result.State, result.Selection = entities.QualificationExcluded, entities.QualificationNone
		result.Reason = "Приём предложений закрыт."
		return result
	}
	if reason := exclusionReason(result.Conditions); reason != "" {
		result.State, result.Selection = entities.QualificationExcluded, entities.QualificationNone
		result.Reason = reason
		return result
	}

	if facts.Status != entities.ProcurementStatusOpen {
		result.ReviewReasons = append(result.ReviewReasons, "Открытый приём предложений не подтверждён.")
	}
	if !facts.EvidenceComplete {
		result.ReviewReasons = append(result.ReviewReasons, "Часть источников недоступна или прочитана не полностью.")
	}

	var confirmed []string
	for _, condition := range facts.Conditions {
		switch condition.Verdict {
		case entities.QualificationNo:
			result.ComplexSubmission = true
			result.PriorityPenalty = 1
			result.ReviewReasons = append(result.ReviewReasons, condition.Note)
		case entities.QualificationYes:
			confirmed = append(confirmed, condition.Note)
		case entities.QualificationUnknown:
			result.ReviewReasons = append(result.ReviewReasons, condition.Note)
		}
	}
	result.NeedsReview = len(result.ReviewReasons) > 0
	if facts.PriceAbsent && facts.Conditions[nmcIndex].Verdict == entities.QualificationUnknown {
		result.Selection = entities.QualificationPreliminary
	}
	result.Reason = strings.Join(confirmed, " ")
	if result.NeedsReview {
		result.Reason = strings.Join(result.ReviewReasons, " ")
	}
	return result
}

func exclusionReason(conditions []entities.QualificationCheck) string {
	for _, condition := range conditions {
		if condition.Verdict != entities.QualificationNo {
			continue
		}
		switch condition.Code {
		case entities.QualificationSoftware, entities.QualificationNMC, entities.QualificationSMB:
			return condition.Note
		}
	}
	return ""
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

	if admission.State == entities.QualificationAdmitted {
		if reason := exclusionReason(admission.Conditions); reason != "" {
			admission.State, admission.Selection = entities.QualificationExcluded, entities.QualificationNone
			admission.Reason = reason
			admission.NeedsReview, admission.ComplexSubmission = false, false
			admission.PriorityPenalty, admission.ReviewReasons = 0, nil
			return admission
		}
		if admission.NeedsReview {
			return admission
		}
	}
	preliminaryValid := confirmed == len(codes)-1 && recordedPriceAbsence(admission.Conditions[nmcIndex])
	if ((admission.State == entities.QualificationAdmitted || admission.Selection == entities.QualificationFull) &&
		confirmed != len(codes)) || (admission.Selection == entities.QualificationPreliminary && !preliminaryValid) {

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
