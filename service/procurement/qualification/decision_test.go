package qualification

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestCheckCard(t *testing.T) {
	deadline := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	at := deadline.Add(-time.Hour)
	price := "1000000.00"
	open := false
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Title:  "Предоставление неисключительных прав на использование программного обеспечения",
			Status: entities.ProcurementStatusOpen, Deadline: &deadline, InitialPrice: &price,
		},
		Currency:   "RUB",
		SmallFirms: &open,
		Properties: map[string]string{"Состав заявки": "Для участия достаточно коммерческого предложения"},
	}
	result := Decide(CheckCard(card, at))
	require.Equal(t, entities.QualificationAdmitted, result.State)
	require.Equal(t, entities.QualificationFull, result.Selection)
	require.Len(t, result.Conditions, 4)
	require.NotEmpty(t, result.Reason)

	price = "1000000.01"
	require.Equal(t, entities.QualificationExcluded, Decide(CheckCard(card, at)).State)
	price = "1000000.00"
	require.Equal(t, entities.QualificationReview, Decide(CheckCard(card, deadline)).State)

	card.InitialPrice, card.Price = nil, &price
	facts := CheckCard(card, at)
	require.Equal(t, entities.QualificationNone, Decide(facts).Selection)
	card.Properties["НМЦ"] = "Не указана"
	facts = CheckCard(card, at)
	require.Equal(t, entities.QualificationNone, Decide(facts).Selection)
	facts.EvidenceComplete = true
	require.Equal(t, entities.QualificationPreliminary, Decide(facts).Selection)
}

func TestCheckCardDistinguishesMixedAndCompatibleEquipment(t *testing.T) {
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Title: "Система межсетевого экранирования", Status: entities.ProcurementStatusOpen,
		},
		Lots: []entities.ProcurementLot{{Items: []entities.ProcurementItem{
			{Name: "Лицензия на использование программного обеспечения", OKPD2: "58.29.50.000"},
			{Name: "Аппаратная реализация", OKPD2: "26.20.11.110"},
		}}},
	}
	facts := CheckCard(card, time.Now())
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[0].Verdict)
	require.NotEmpty(t, facts.Conditions[0].Note)
}
