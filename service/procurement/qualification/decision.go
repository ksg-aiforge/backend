package qualification

import (
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func Decide(facts entities.QualificationFacts) entities.QualificationAdmission {
	result := entities.QualificationAdmission{
		LotID: facts.LotID, Conditions: facts.Conditions[:],
		State: entities.QualificationReview, Selection: entities.QualificationNone,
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
